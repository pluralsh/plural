// Package browser runs the sandbox's visible Chromium (DBX-45): Xvfb, Chromium with a CDP port the agent's
// Playwright MCP drives, the display's streamer on localhost, and the /preview/:port/* reverse proxy. The
// streamer is voxl (H.264, bridged to /browser/stream) when the image ships it, else x11vnc (RFB for noVNC,
// bridged to /browser/vnc). The browser starts on demand (StartBrowser, a viewer, or the first CDP connection)
// and stops when idle.
package browser

import (
	"bufio"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net"
	"net/http"
	neturl "net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"google.golang.org/protobuf/types/known/timestamppb"

	devboxv1 "github.com/pluralsh/plural/go/deployment-operator/pkg/devbox/api/v1"
	"github.com/pluralsh/plural/go/deployment-operator/pkg/devbox/daemon/cgroup"
	"github.com/pluralsh/plural/go/deployment-operator/pkg/devbox/daemon/internal/clock"
	"github.com/pluralsh/plural/go/deployment-operator/pkg/devbox/daemon/proc"
)

// Defaults.
const (
	DefaultDisplay     = ":99"
	DefaultCDPPort     = 9222
	DefaultVNCPort     = 5900
	DefaultVoxlPort    = 6901
	DefaultIdleTimeout = 15 * time.Minute
	VNCPath            = "/browser/vnc"
	StreamPath         = devboxv1.BrowserStreamPath
	// voxlMaxKbps caps voxl's adaptive bitrate (30 Mbps by default) for a stream that crosses KAS and the
	// gateway. It only binds while the screen moves: voxl re-encodes still regions sharply outside the cap.
	voxlMaxKbps = 20000
	// startTimeout bounds a whole start, within console's 30s deadline on the OpenStream that triggers it, so
	// the caller sees why it failed.
	startTimeout = 20 * time.Second
	// outputTail is how much of a browser process's output a start failure reports.
	outputTail = 2 << 10
)

// Options configure a Browser.
type Options struct {
	Chromium string
	Xvfb     string
	X11VNC   string
	Voxl     string
	// Xsettingsd serves the display's Xft/DPI, which Chromium scales to live (SetScale).
	Xsettingsd string
	Display    string
	// CDPPort is the localhost port agents connect to; the daemon proxies it to Chromium's own port (CDPPort+1)
	// so the first connection can start the browser.
	CDPPort    int
	VNCPort    int
	VoxlPort   int
	ProfileDir string
	ExtraFlags []string
	// Workload is the capped cgroup the browser's processes start in (nil: uncapped).
	Workload *cgroup.Placement
	// Prepare runs before each Chromium start, e.g. to trust the egress CA; a failure is logged, not fatal.
	Prepare     func(ctx context.Context) error
	IdleTimeout time.Duration
	Env         func() []string
	Supervisor  *proc.Supervisor
	Clock       clock.Clock
	Log         *slog.Logger
}

// Browser manages the browser stack.
type Browser struct {
	opts Options
	log  *slog.Logger
	// voxl streams the display when the image ships it; voxlPassword guards its localhost port.
	voxl         bool
	voxlPassword string
	// scaling: voxl viewers can ask for their device pixel ratio (SetScale), as xsettingsd is installed
	scaling bool

	mu sync.Mutex
	// xsettings is the running xsettingsd, and scale the device pixel ratio it serves Chromium
	xsettings *proc.Process
	scale     float64
	// fitScale is the scale Chromium's windows were last fitted at (fitWindows)
	fitScale float64
	running  bool
	starting chan struct{}
	procs    []*proc.Process
	started  time.Time
	width    int32
	height   int32
	startErr error

	streams      atomic.Int64
	lastActivity atomic.Int64
}

// New returns a Browser.
func New(opts Options) *Browser {
	if opts.Chromium == "" {
		opts.Chromium = firstExisting(os.Getenv("DEVBOX_CHROMIUM"), "/usr/bin/chromium", "/usr/bin/chromium-browser", "/usr/bin/google-chrome")
	}
	if opts.Xvfb == "" {
		opts.Xvfb = "Xvfb"
	}
	if opts.X11VNC == "" {
		opts.X11VNC = "x11vnc"
	}
	if opts.Display == "" {
		opts.Display = DefaultDisplay
	}
	if opts.CDPPort == 0 {
		opts.CDPPort = DefaultCDPPort
	}
	if opts.VNCPort == 0 {
		opts.VNCPort = DefaultVNCPort
	}
	if opts.Voxl == "" {
		opts.Voxl = "voxl"
	}
	if opts.Xsettingsd == "" {
		opts.Xsettingsd = "xsettingsd"
	}
	if opts.VoxlPort == 0 {
		opts.VoxlPort = DefaultVoxlPort
	}
	if opts.IdleTimeout == 0 {
		opts.IdleTimeout = DefaultIdleTimeout
	}
	if opts.Env == nil {
		opts.Env = os.Environ
	}
	if opts.Clock == nil {
		opts.Clock = clock.Real{}
	}
	if opts.Log == nil {
		opts.Log = slog.Default()
	}
	if opts.Supervisor == nil {
		opts.Supervisor = proc.NewSupervisor(opts.Log)
	}
	b := &Browser{opts: opts, log: opts.Log.With("component", "browser")}
	if _, err := exec.LookPath(opts.Voxl); err == nil {
		b.voxl, b.voxlPassword = true, rand.Text()
		_, err := exec.LookPath(opts.Xsettingsd)
		b.scaling = err == nil
	}
	b.touch()
	return b
}

func firstExisting(paths ...string) string {
	for _, p := range paths {
		if p == "" {
			continue
		}
		if _, err := os.Stat(p); err == nil {
			return p
		}
	}
	return "chromium"
}

// Available reports whether Chromium, Xvfb and a streamer (voxl or x11vnc) are installed.
func (b *Browser) Available() bool {
	for _, bin := range []string{b.opts.Chromium, b.opts.Xvfb, b.streamer()} {
		if _, err := exec.LookPath(bin); err != nil {
			return false
		}
	}
	return true
}

func (b *Browser) touch() { b.lastActivity.Store(b.opts.Clock.Now().UnixNano()) }

// LastActivity is the last time a viewer or agent sent something over a stream, or the browser was started.
func (b *Browser) LastActivity() time.Time { return time.Unix(0, b.lastActivity.Load()) }

// Streams is the number of open VNC/CDP/preview streams.
func (b *Browser) Streams() int { return int(b.streams.Load()) }

func (b *Browser) internalCDPPort() int { return b.opts.CDPPort + 1 }

func (b *Browser) streamer() string {
	if b.voxl {
		return b.opts.Voxl
	}
	return b.opts.X11VNC
}

func (b *Browser) streamerPort() int {
	if b.voxl {
		return b.opts.VoxlPort
	}
	return b.opts.VNCPort
}

// StreamPath is the daemon path viewers connect to: StreamPath with voxl, else VNCPath.
func (b *Browser) StreamPath() string {
	if b.voxl {
		return StreamPath
	}
	return VNCPath
}

// Info returns the browser state.
func (b *Browser) Info() *devboxv1.BrowserInfo {
	b.mu.Lock()
	defer b.mu.Unlock()
	info := &devboxv1.BrowserInfo{Running: b.running, VncPath: b.StreamPath(), CdpPort: int32(b.opts.CDPPort), Width: b.width, Height: b.height}
	if b.running {
		info.StartedAt = timestamppb.New(b.started)
	}
	return info
}

// Start starts Xvfb, the streamer and Chromium if they aren't running.
func (b *Browser) Start(ctx context.Context, width, height int32, url string) (*devboxv1.BrowserInfo, error) {
	if width <= 0 {
		width = 1280
	}
	if height <= 0 {
		height = 800
	}
	for {
		b.mu.Lock()
		if b.running {
			b.mu.Unlock()
			if url != "" {
				b.open(ctx, url)
			}
			return b.Info(), nil
		}
		if wait := b.starting; wait != nil {
			b.mu.Unlock()
			select {
			case <-wait:
				b.mu.Lock()
				err := b.startErr
				b.mu.Unlock()
				if err != nil {
					return nil, err
				}
				continue
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		b.starting = make(chan struct{})
		b.mu.Unlock()
		err := b.start(width, height, url)
		b.mu.Lock()
		b.startErr = err
		close(b.starting)
		b.starting = nil
		b.mu.Unlock()
		if err != nil {
			return nil, err
		}
		b.touch()
		return b.Info(), nil
	}
}

// started is a browser process being started and the tail of its output.
type started struct {
	p   *proc.Process
	out *tail
}

func (b *Browser) spawn(name string, args ...string) (started, error) {
	return b.spawnEnv(name, nil, args...)
}

func (b *Browser) spawnEnv(name string, env []string, args ...string) (started, error) {
	cmd := exec.Command(args[0], args[1:]...)
	cmd.Env = append(append(b.opts.Env(), "DISPLAY="+b.opts.Display), env...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	b.opts.Workload.Apply(cmd)
	out := &tail{max: outputTail}
	cmd.Stdout, cmd.Stderr = out, out
	// Browser processes don't count as user activity on their own; stream bytes do.
	p, err := b.opts.Supervisor.Spawn(name, cmd, cmd.Start, true)
	if err == nil {
		_ = proc.Deprioritize(p.Pid())
	}
	return started{p: p, out: out}, err
}

func (b *Browser) start(width, height int32, url string) error {
	var procs []started
	fail := func(err error) error {
		for i := len(procs) - 1; i >= 0; i-- {
			_ = b.opts.Supervisor.Stop(procs[i].p, 2*time.Second)
		}
		b.log.Warn("browser didn't start", "err", err)
		return err
	}
	screenW, screenH := width, height
	if b.voxl {
		// voxl shrinks the screen to each viewer's window and Chromium follows (ServeStream); until a viewer
		// connects, Chromium keeps a desktop-sized window
		screenW, screenH = maxScreenWidth, maxScreenHeight
		width, height = initialWindowWidth, initialWindowHeight
	}
	deadline := time.Now().Add(startTimeout)
	display := strings.TrimPrefix(b.opts.Display, ":")
	sock := filepath.Join("/tmp/.X11-unix", "X"+display)
	if _, err := os.Stat(sock); err != nil {
		s, err := b.spawn("xvfb", b.opts.Xvfb, b.opts.Display, "-screen", "0", fmt.Sprintf("%dx%dx24", screenW, screenH), "-nolisten", "tcp", "-ac")
		if err != nil {
			return fail(fmt.Errorf("start Xvfb: %w", err))
		}
		procs = append(procs, s)
		if err := waitFor(func() bool { _, err := os.Stat(sock); return err == nil }, deadline, procs); err != nil {
			return fail(fmt.Errorf("xvfb didn't start: %w", err))
		}
	}
	// Nothing else sets a cursor, so once Chromium's last window closes the pointer sits on the root window
	// and X draws its default cross, which the stream forwards. An arrow there; a failure keeps the cross.
	b.arrowCursor()
	s, err := b.spawnStreamer()
	if err != nil {
		return fail(fmt.Errorf("start %s: %w", b.streamer(), err))
	}
	procs = append(procs, s)
	var xsettings *proc.Process
	if b.scaling {
		// before Chromium, which reads the display's scale at startup and follows it after
		if s, err := b.spawnXsettings(); err != nil {
			b.log.Warn("start xsettingsd; the browser stays at one pixel per CSS pixel", "err", err)
		} else {
			procs = append(procs, s)
			xsettings = s.p
		}
	}
	profile := b.opts.ProfileDir
	if profile == "" {
		profile = filepath.Join(os.TempDir(), "devbox-chromium")
	}
	_ = os.MkdirAll(profile, 0o700)
	_ = os.Remove(filepath.Join(profile, "SingletonLock"))
	if b.opts.Prepare != nil {
		pctx, cancel := context.WithDeadline(context.Background(), deadline)
		err := b.opts.Prepare(pctx)
		cancel()
		if err != nil {
			b.log.Warn("preparing the browser", "err", err)
		}
	}
	args := make([]string, 0, 14+len(b.opts.ExtraFlags))
	// The box's sandbox (gVisor) is the isolation boundary, and Chromium's own sandbox can't start inside it.
	// The window is a pixel past the screen, which Chromium would otherwise fall a pixel short of (fitWindows).
	// Xvfb has no desktop color scheme, so Appearance → Device stays light; --force-dark-mode loads it dark.
	args = append(args, b.opts.Chromium, "--no-sandbox",
		"--no-first-run", "--no-default-browser-check", "--force-dark-mode", "--disable-dev-shm-usage", "--disable-background-networking",
		"--remote-debugging-address=127.0.0.1", "--remote-debugging-port="+strconv.Itoa(b.internalCDPPort()),
		"--user-data-dir="+profile, fmt.Sprintf("--window-size=%d,%d", width+1, height+1), "--window-position=0,0", "--start-maximized",
	)
	args = append(args, b.opts.ExtraFlags...)
	if url == "" {
		url = "about:blank"
	}
	args = append(args, url)
	s, err = b.spawn("chromium", args...)
	if err != nil {
		return fail(fmt.Errorf("start chromium: %w", err))
	}
	procs = append(procs, s)
	if err := waitFor(func() bool { return dialable(b.internalCDPPort()) && dialable(b.streamerPort()) }, deadline, procs); err != nil {
		return fail(fmt.Errorf("chromium or %s didn't come up: %w", b.streamer(), err))
	}
	running := make([]*proc.Process, len(procs))
	for i, s := range procs {
		running[i] = s.p
	}
	b.mu.Lock()
	b.running, b.procs, b.started, b.width, b.height = true, running, b.opts.Clock.Now(), width, height
	b.xsettings, b.scale = xsettings, 1
	b.mu.Unlock()
	for _, p := range running {
		go b.watch(p)
	}
	b.log.Info("browser started", "display", b.opts.Display, "cdp", b.opts.CDPPort, "streamer", b.streamer(), "port", b.streamerPort())
	return nil
}

// spawnStreamer starts voxl or x11vnc on localhost. voxl's password stays out of its arguments, where any process
// could read it.
func (b *Browser) spawnStreamer() (started, error) {
	if !b.voxl {
		return b.spawn("x11vnc", b.opts.X11VNC, "-display", b.opts.Display, "-rfbport", strconv.Itoa(b.opts.VNCPort), "-localhost",
			"-forever", "-shared", "-nopw", "-quiet", "-noxdamage")
	}
	return b.spawnEnv("voxl", []string{"VOXL_PASSWORD=" + b.voxlPassword}, b.opts.Voxl,
		"--addr=127.0.0.1", "--port="+strconv.Itoa(b.opts.VoxlPort), "--max-kbps="+strconv.Itoa(voxlMaxKbps),
		"--audio-enabled=false", "--microphone-enabled=false", "--file-transfers=none",
		// viewers size the screen in their own device pixels: those that tell us their pixel ratio
		// (SetScale) ask for it times their view, and Chromium renders at that ratio
		"--enable-resize", "--resize-scale=1")
}

// arrowCursor sets the root window's cursor to an arrow. It retries until the display accepts clients, and a
// failure is logged rather than failing the start.
func (b *Browser) arrowCursor() {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	var last error
	var out []byte
	for {
		cmd := exec.CommandContext(ctx, "xsetroot", "-cursor_name", "left_ptr")
		cmd.Env = append(b.opts.Env(), "DISPLAY="+b.opts.Display)
		out, last = cmd.CombinedOutput()
		if last == nil {
			return
		}
		if errors.Is(last, exec.ErrNotFound) {
			break
		}
		select {
		case <-ctx.Done():
		case <-time.After(100 * time.Millisecond):
			continue
		}
		break
	}
	b.log.Warn("set the screen's cursor; the bare screen keeps X's cross", "err", last, "output", string(out))
}

func (b *Browser) xsettingsPath() string {
	return filepath.Join(os.TempDir(), "devbox-xsettings-"+strings.TrimPrefix(b.opts.Display, ":")+".conf")
}

func writeXsettings(path string, scale float64) error {
	return os.WriteFile(path, fmt.Appendf(nil, "Xft/DPI %d\n", int(math.Round(96*scale*1024))), 0o600)
}

func (b *Browser) spawnXsettings() (started, error) {
	path := b.xsettingsPath()
	if err := writeXsettings(path, 1); err != nil {
		return started{}, err
	}
	return b.spawn("xsettingsd", b.opts.Xsettingsd, "-c", path)
}

// SetScale has Chromium render scale device pixels per CSS pixel, so a viewer with that pixel ratio gets a
// sharp stream of a screen scale times its view, with pages laid out at the view's size. Chromium follows
// xsettingsd's Xft/DPI live; the last viewer to ask wins.
func (b *Browser) SetScale(scale float64) error {
	scale = math.Round(min(max(scale, 1), maxScale)*4) / 4
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.xsettings == nil || scale == b.scale {
		return nil
	}
	if err := writeXsettings(b.xsettingsPath(), scale); err != nil {
		return err
	}
	if err := syscall.Kill(b.xsettings.Pid(), syscall.SIGHUP); err != nil {
		return err
	}
	b.scale = scale
	b.log.Info("browser scale", "scale", scale)
	return nil
}

// watch tears the stack down when one of its processes dies.
func (b *Browser) watch(p *proc.Process) {
	<-p.Done()
	b.mu.Lock()
	mine := false
	for _, q := range b.procs {
		mine = mine || q == p
	}
	b.mu.Unlock()
	if mine {
		b.log.Warn("browser process exited", "name", p.Name)
		b.Stop()
	}
}

// open asks Chromium to open a URL in a new tab.
func (b *Browser) open(ctx context.Context, target string) {
	d := net.Dialer{Timeout: 2 * time.Second}
	c, err := d.DialContext(ctx, "tcp", fmt.Sprintf("127.0.0.1:%d", b.internalCDPPort()))
	if err != nil {
		return
	}
	defer c.Close()
	// Chromium can hold the connection open after answering, so read one response rather than to EOF.
	_ = c.SetDeadline(time.Now().Add(5 * time.Second))
	req := fmt.Sprintf("PUT /json/new?%s HTTP/1.1\r\nHost: 127.0.0.1\r\nConnection: close\r\n\r\n", neturl.QueryEscape(target))
	if _, err := c.Write([]byte(req)); err != nil {
		return
	}
	resp, err := http.ReadResponse(bufio.NewReader(c), nil)
	if err != nil {
		return
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
	_ = resp.Body.Close()
}

// Stop stops the browser stack.
func (b *Browser) Stop() *devboxv1.BrowserInfo {
	b.mu.Lock()
	procs := b.procs
	b.procs, b.running, b.xsettings = nil, false, nil
	b.mu.Unlock()
	for i := len(procs) - 1; i >= 0; i-- {
		_ = b.opts.Supervisor.Stop(procs[i], 3*time.Second)
	}
	return b.Info()
}

// IdleLoop stops the browser after IdleTimeout without streams or stream bytes.
func (b *Browser) IdleLoop(ctx context.Context) {
	t := b.opts.Clock.NewTicker(time.Minute)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C():
			b.mu.Lock()
			running := b.running
			b.mu.Unlock()
			if running && b.Streams() == 0 && b.opts.Clock.Since(b.LastActivity()) >= b.opts.IdleTimeout {
				b.log.Info("stopping idle browser")
				b.Stop()
			}
		}
	}
}

// ServeCDP accepts agent CDP connections on 127.0.0.1:CDPPort, starting the browser on first use.
func (b *Browser) ServeCDP(ctx context.Context) error {
	ln, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", b.opts.CDPPort))
	if err != nil {
		return err
	}
	go func() {
		<-ctx.Done()
		_ = ln.Close()
	}()
	for {
		c, err := ln.Accept()
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return err
		}
		go func() {
			defer c.Close()
			if _, err := b.Start(ctx, 0, 0, ""); err != nil {
				b.log.Warn("start browser for CDP", "err", err)
				return
			}
			up, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", b.internalCDPPort()), 5*time.Second)
			if err != nil {
				return
			}
			defer up.Close()
			b.Pipe(c, up)
		}()
	}
}

// Pipe copies bytes both ways between a client and the browser side, counting the stream. Only the client's bytes
// count as activity: what the browser sends back (CDP events, screen updates) flows whenever a page is busy, polling
// or retrying a dead server, with nobody using it, and counting it kept the box awake for as long as an agent's
// browser tool stayed connected.
func (b *Browser) Pipe(client, upstream io.ReadWriteCloser) {
	b.streams.Add(1)
	defer b.streams.Add(-1)
	done := make(chan struct{}, 2)
	go func() {
		_, _ = io.Copy(&activityWriter{w: upstream, b: b}, client)
		done <- struct{}{}
	}()
	go func() {
		_, _ = io.Copy(client, upstream)
		done <- struct{}{}
	}()
	<-done
	_ = client.Close()
	_ = upstream.Close()
	<-done
}

type activityWriter struct {
	w io.Writer
	b *Browser
}

func (a *activityWriter) Write(p []byte) (int, error) {
	a.b.touch()
	return a.w.Write(p)
}

func dialable(port int) bool {
	c, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", port), 200*time.Millisecond)
	if err != nil {
		return false
	}
	_ = c.Close()
	return true
}

// waitFor polls cond until deadline, failing early with its output once one of procs exits.
func waitFor(cond func() bool, deadline time.Time, procs []started) error {
	for time.Now().Before(deadline) {
		if cond() {
			return nil
		}
		for _, s := range procs {
			select {
			case <-s.p.Done():
				return fmt.Errorf("%s exited (%w): %s", s.p.Name, s.p.Err(), s.out)
			default:
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	return errors.New("timed out")
}

// tail keeps the last max bytes written to it.
type tail struct {
	mu  sync.Mutex
	max int
	buf []byte
}

func (t *tail) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.buf = append(t.buf, p...)
	if over := len(t.buf) - t.max; over > 0 {
		t.buf = append(t.buf[:0], t.buf[over:]...)
	}
	return len(p), nil
}

func (t *tail) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return strings.TrimSpace(string(t.buf))
}

// PlaywrightOutputDir is where playwright-mcp writes screenshots, snapshots and traces, under the home: one place
// for every session, rather than a .playwright-mcp under each session's working directory. The file tree shows it
// though it's a dot directory (see files.VisibleDotDirs).
const PlaywrightOutputDir = ".playwright-mcp"

// PlaywrightMCP is the stdio MCP server entry that drives this browser, added to every session when the image
// ships playwright-mcp. Its output goes to PlaywrightOutputDir under home, when there is one.
func (b *Browser) PlaywrightMCP(command, home string) map[string]any {
	args := []any{"--cdp-endpoint", fmt.Sprintf("http://127.0.0.1:%d", b.opts.CDPPort)}
	if home != "" {
		args = append(args, "--output-dir", filepath.Join(home, PlaywrightOutputDir))
	}
	return map[string]any{
		"name":    "playwright",
		"command": command,
		"args":    args,
		"env":     []any{},
	}
}
