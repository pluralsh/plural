package api

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"go.uber.org/zap"
)

var (
	ErrUnsupportedProxyJWTToken = errors.New("unsupported proxy token format")
	// ErrNotInternal is a jwt of the console's own user which the console didn't mint to reach a cluster itself.
	ErrNotInternal = errors.New("the console's user is only let in with a jwt the console minted for itself")
	// ErrTokenRejected is a validly signed console jwt which may never reach a cluster: one of a type KAS doesn't accept, or
	// a jit credential for another cluster.  It is final, KAS doesn't ask console about it either.
	ErrTokenRejected = errors.New("the jwt may not be used against this cluster")
)

// ConsoleUserEmail is the console's own user, which it reaches clusters as.  KAS only lets it in with a jwt carrying
// InternalClaim, which only the console's own path to KAS mints (Console.Deployments.Clusters.control_plane/3), so a token
// for that user from anywhere else, an access token, a federated credential's exchange, can't be used against a cluster.
const (
	ConsoleUserEmail = "console@plural.sh"
	InternalClaim    = "plrl.internal"
)

// TokenTypeClaim is the type console mints a jwt as.  KAS only accepts TokenTypeAccess, a user's own jwt, and TokenTypeJIT, a
// just-in-time credential, so console's other jwts, like the short-lived sudo ones for its own api, never reach a cluster.
// Jwts minted before console set it carry none, and are user jwts as well.
const (
	TokenTypeClaim  = "typ"
	TokenTypeAccess = "access"
	TokenTypeJIT    = "jit"
)

// A TokenTypeJIT jwt is a user's credential for the one cluster an approved request named in ClusterClaim, JITClaim is that
// request.  It alone grants the user a group named with JITGroupPrefix, which operators bind in their RBAC, so KAS strips
// those groups from any other jwt and refuses a jit one for any other cluster.
const (
	ClusterClaim   = "plrl.cluster"
	JITClaim       = "plrl.jit"
	JITGroupPrefix = "plrl:jit:"
)

// ClusterWriteScope is the scope a jwt restricted by any needs to reach a cluster.  The Kubernetes api knows nothing of
// console's scopes, so only one covering anything done to a cluster will do.
const ClusterWriteScope = "cluster.write"

type proxyJWTClaims struct {
	jwt.RegisteredClaims

	Email  string   `json:"user.email"`
	Groups []string `json:"groups"`
	Salt   string   `json:"plrl.salt"`
	SaltTs int64    `json:"plrl.ts"`
	// Internal marks a jwt the console minted to reach a cluster itself, see InternalClaim
	Internal bool `json:"plrl.internal"`
	// Type is the TokenTypeClaim, empty for jwts minted before console set it
	Type string `json:"typ"`
	// Cluster is the ClusterClaim, the only cluster a jit jwt is good for
	Cluster string `json:"plrl.cluster"`
	// JIT is the JITClaim, the approved request a jit jwt was minted for
	JIT string `json:"plrl.jit"`
	// Scopes are the console apis a jwt is restricted to, empty if it isn't
	Scopes []string `json:"scopes"`
}

type JWTProxyAuthorizer struct {
	log    *zap.Logger
	secret []byte
	jwks   JwksSource
	salt   SaltSource
}

// NewJWTProxyAuthorizer validates console jwts locally: the RS256 ones console signs with its keys, whose public half is read
// from its JWKS by the jwt's kid, and, only if a secret is given, the HS256-512 ones it signed with a shared secret before
// it had keys.  If salt is set, jwts must also carry a valid `plrl.salt` claim, so a leaked key alone isn't enough to forge
// one.  It is nil if there is nothing to validate with, and jwts are then checked by console.
func NewJWTProxyAuthorizer(logger *zap.Logger, secret []byte, salt SaltSource, jwks JwksSource) *JWTProxyAuthorizer {
	if len(secret) == 0 && jwks == nil {
		return nil
	}

	return &JWTProxyAuthorizer{log: logger, secret: secret, salt: salt, jwks: jwks}
}

// Authorize validates a console jwt sent to reach the cluster clusterId.  A validly signed jwt which may not reach it is
// ErrTokenRejected, anything this can't decide on is left to console.
func (a *JWTProxyAuthorizer) Authorize(ctx context.Context, token, clusterId string) (*AuthorizeProxyUserResponse, error) {
	// A quick format check avoids expensive parser work for non-JWT opaque tokens.
	if strings.Count(token, ".") != 2 {
		return nil, ErrUnsupportedProxyJWTToken
	}

	claims := &proxyJWTClaims{}
	_, err := jwt.ParseWithClaims(token, claims, func(t *jwt.Token) (interface{}, error) {
		switch t.Method.(type) {
		case *jwt.SigningMethodRSA:
			if a.jwks == nil {
				return nil, errors.New("no jwks to validate the signature with")
			}
			kid, _ := t.Header["kid"].(string)
			if kid == "" {
				return nil, errors.New("jwt names no key")
			}
			return a.jwks.Key(ctx, kid)
		case *jwt.SigningMethodHMAC:
			if len(a.secret) == 0 {
				return nil, errors.New("hmac signed jwts are no longer accepted")
			}
			return a.secret, nil
		default:
			return nil, fmt.Errorf("unexpected signing method: %v", t.Header["alg"])
		}
	}, jwt.WithValidMethods([]string{"RS256", "HS256", "HS384", "HS512"}))
	if err != nil {
		return nil, fmt.Errorf("could not parse jwt: %w", err)
	}

	if len(claims.Scopes) > 0 && !slices.Contains(claims.Scopes, ClusterWriteScope) {
		return nil, fmt.Errorf("%w: its scopes don't include %s", ErrTokenRejected, ClusterWriteScope)
	}

	groups, err := authorizedGroups(claims, clusterId)
	if err != nil {
		return nil, err
	}

	userID := strings.TrimPrefix(claims.Subject, "user:")
	email := claims.Email
	if userID == "" || email == "" {
		return nil, fmt.Errorf("required user claims are missing")
	}
	if strings.EqualFold(email, ConsoleUserEmail) && !claims.Internal {
		return nil, ErrNotInternal
	}

	saltClaims := SaltClaims{UserID: userID, Timestamp: claims.SaltTs, Salt: claims.Salt}
	if claims.ExpiresAt != nil {
		saltClaims.ExpiresAt = &claims.ExpiresAt.Time
	}
	if err := VerifySaltClaim(ctx, a.salt, saltClaims, time.Now()); err != nil {
		return nil, fmt.Errorf("could not verify jwt salt: %w", err)
	}

	if claims.Type == TokenTypeJIT {
		a.log.Info("authorized proxy user with a jit credential",
			zap.String("user_id", userID),
			zap.String("email", email),
			zap.Strings("groups", groups),
			zap.String("jit_request_id", claims.JIT),
			zap.String("cluster_id", claims.Cluster),
		)
	} else {
		a.log.Debug("authorized proxy user",
			zap.String("user_id", userID),
			zap.String("email", email),
			zap.Strings("groups", groups),
		)
	}

	return &AuthorizeProxyUserResponse{
		User: &User{
			Id:       userID,
			Username: email,
			Email:    email,
		},
		AccessAs: &AccessAsProxyAuthorization{
			AccessAs: &AccessAsProxyAuthorization_User{
				User: &AccessAsUserAuthorization{
					Groups: groups,
				},
			},
		},
	}, nil
}

// authorizedGroups are the groups a jwt of an accepted type impersonates on clusterId: all of a jit jwt's for the cluster it
// was minted for, and those of any other jwt but the jit ones.
func authorizedGroups(claims *proxyJWTClaims, clusterId string) ([]string, error) {
	switch claims.Type {
	case "", TokenTypeAccess:
		return WithoutJITGroups(claims.Groups), nil
	case TokenTypeJIT:
		if claims.Cluster == "" || clusterId == "" {
			return nil, fmt.Errorf("%w: a jit jwt names no cluster", ErrTokenRejected)
		}
		if !strings.EqualFold(strings.TrimSpace(claims.Cluster), strings.TrimSpace(clusterId)) {
			return nil, fmt.Errorf("%w: a jit jwt for cluster %s used against %s", ErrTokenRejected, claims.Cluster, clusterId)
		}
		return claims.Groups, nil
	default:
		return nil, fmt.Errorf("%w: a %q jwt", ErrTokenRejected, claims.Type)
	}
}

// WithoutJITGroups drops the groups only a jit jwt may carry, see JITGroupPrefix, in any case.
func WithoutJITGroups(groups []string) []string {
	var kept []string
	for _, group := range groups {
		if len(group) < len(JITGroupPrefix) || !strings.EqualFold(group[:len(JITGroupPrefix)], JITGroupPrefix) {
			kept = append(kept, group)
		}
	}
	return kept
}
