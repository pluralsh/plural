package server

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
	"go.uber.org/zap"

	"github.com/pluralsh/plural/go/nexus/internal/config"
	"github.com/pluralsh/plural/go/nexus/internal/console"
	"github.com/pluralsh/plural/go/nexus/internal/log"
	nexusmw "github.com/pluralsh/plural/go/nexus/internal/middleware"
	"github.com/pluralsh/plural/go/nexus/internal/router"
)

// Server represents the HTTP server with graceful shutdown support
type Server struct {
	config         *config.ServerConfig
	logger         *zap.Logger
	httpServer     *http.Server
	router         chi.Router
	consoleClient  console.Client
	bifrostHandler *router.Handler
}

// New creates a new HTTP server instance with Chi router
func New(cfg *config.ServerConfig, consoleClient console.Client) *Server {
	return &Server{
		config:        cfg,
		logger:        log.Logger(),
		consoleClient: consoleClient,
		router:        chi.NewRouter(),
	}
}

// SetupRoutes configures all routes and middleware
func (s *Server) SetupRoutes() {
	r := s.router

	// health endpoints are also served unprefixed so load balancers sharing a health check path
	// across backends (e.g. an ALB on the console ingress) can probe nexus directly
	r.Use(stripPrefixExcept(s.config.Path, "/health", "/healthz", "/ready"))
	r.Use(middleware.RequestID)
	r.Use(middleware.RealIP)
	r.Use(nexusmw.RequestLogger())
	r.Use(nexusmw.Recovery())

	// Health endpoints (no auth required) - with short timeout
	r.Group(func(r chi.Router) {
		r.Use(middleware.Timeout(30 * time.Second)) // Short timeout for health checks
		r.Get("/health", HealthHandler())
		r.Get("/healthz", HealthHandler())
		r.Get("/ready", ReadyHandler(s.consoleClient))
	})

	// AI Proxy routes (Bifrost) - Protected with authentication
	s.logger.Info("mounting authenticated Bifrost handler on /")
	r.Group(func(r chi.Router) {
		// 30 minute timeout for long-running streaming AI responses
		r.Use(middleware.Timeout(30 * time.Minute))
		r.Use(nexusmw.Auth(s.consoleClient))
		r.Mount("/", s.bifrostHandler)
	})
}

// stripPrefixExcept behaves like middleware.StripPrefix but leaves the given exact paths untouched
func stripPrefixExcept(prefix string, paths ...string) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		stripped := http.StripPrefix(prefix, next)
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if slices.Contains(paths, r.URL.Path) {
				next.ServeHTTP(w, r)
				return
			}
			stripped.ServeHTTP(w, r)
		})
	}
}

// Start initializes and starts the HTTP server
// Returns a ready channel that will be closed when the server is listening and ready to accept connections
func (s *Server) Start(ctx context.Context) (<-chan struct{}, error) {
	bifrostHandler, err := router.NewHandler(s.consoleClient)
	if err != nil {
		return nil, fmt.Errorf("failed to initialize Bifrost handler: %w", err)
	}
	s.bifrostHandler = bifrostHandler

	// Setup routes
	s.SetupRoutes()

	addr := s.config.Address
	if addr == "" {
		addr = ":8080" // Default
	}

	// Use configured timeouts or defaults
	readTimeout := s.config.ReadTimeout
	if readTimeout == 0 {
		readTimeout = 15 * time.Second
	}

	// WriteTimeout is set to 0 (no timeout) to support long-running streaming responses
	// The middleware.Timeout in route handlers will handle request-level timeouts instead
	writeTimeout := time.Duration(0) // No timeout for streaming

	idleTimeout := s.config.IdleTimeout
	if idleTimeout == 0 {
		idleTimeout = 120 * time.Second
	}

	s.httpServer = &http.Server{
		Addr:              addr,
		Handler:           s.router,
		ReadTimeout:       readTimeout,
		ReadHeaderTimeout: 5 * time.Second,
		WriteTimeout:      writeTimeout, // 0 = no timeout, allows infinite streaming
		IdleTimeout:       idleTimeout,
		MaxHeaderBytes:    1 << 20, // 1 MB
		TLSConfig: &tls.Config{
			MinVersion: tls.VersionTLS12,
		},
	}

	protocol := "HTTP"
	if s.config.CertificateFile != "" {
		protocol = "HTTPS"
	}
	s.logger.Info("starting server",
		zap.String("protocol", protocol),
		zap.String("address", addr),
	)

	ready := make(chan struct{})
	errChan := make(chan error, 1)

	go func() {
		var serveErr error
		if s.config.CertificateFile != "" {
			serveErr = s.httpServer.ListenAndServeTLS(s.config.CertificateFile, s.config.KeyFile)
		} else {
			serveErr = s.httpServer.ListenAndServe()
		}
		if serveErr != nil && !errors.Is(serveErr, http.ErrServerClosed) {
			errChan <- fmt.Errorf("server error: %w", serveErr)
		}
	}()

	// Signal that server is ready (listening on port)
	// Note: There's a small race condition here - the server might not be fully ready
	// to accept connections yet, but this is the best we can do without modifying http.Server
	close(ready)

	go func() {
		// Wait for context cancellation or server error
		select {
		case <-ctx.Done():
			if err := s.Shutdown(context.Background()); err != nil {
				errChan <- err
			}
		case err := <-errChan:
			s.logger.Error("HTTP server encountered an error", zap.Error(err))
		}
	}()

	return ready, nil
}

// Shutdown gracefully shuts down the HTTP server
func (s *Server) Shutdown(ctx context.Context) error {
	if s.httpServer == nil {
		return nil
	}

	s.logger.Info("shutting down HTTP server")

	// Create shutdown context with timeout
	shutdownTimeout := 30 * time.Second
	if deadline, ok := ctx.Deadline(); ok {
		shutdownTimeout = time.Until(deadline)
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
	defer cancel()

	if err := s.httpServer.Shutdown(shutdownCtx); err != nil {
		s.logger.Error("error during server shutdown", zap.Error(err))
		return fmt.Errorf("server shutdown error: %w", err)
	}

	s.bifrostHandler.Shutdown()

	s.logger.Info("HTTP server shutdown complete")
	return nil
}

// Addr returns the server's listening address
func (s *Server) Addr() string {
	if s.httpServer != nil {
		return s.httpServer.Addr
	}
	return ""
}
