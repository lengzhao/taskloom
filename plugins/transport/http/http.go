// Package http owns an HTTP listener and mounts module routes, without task rules.
package http

import (
	"bufio"
	"github.com/gorilla/websocket"
	"net/url"

	"context"
	"errors"
	"github.com/lengzhao/taskloom/runtime/httpx"
	"io"
	"log/slog"
	"net"
	stdhttp "net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/lengzhao/pluginkit"
	"github.com/lengzhao/taskloom/cap/httpapi"
)

type Config struct {
	Listen    string `json:"listen"`
	APIPrefix string `json:"apiPrefix"`
	// Origin is the one browser origin allowed to call the API. Plain http is
	// accepted only for a loopback host; anything reachable elsewhere uses https.
	Origin       string `json:"origin"`
	ReadTimeout  string `json:"readTimeout"`
	WriteTimeout string `json:"writeTimeout"`
}

func (c *Config) SetDefaults() {
	if c.Listen == "" {
		c.Listen = "127.0.0.1:8080"
	}
	if c.APIPrefix == "" {
		c.APIPrefix = "/v1"
	}
	if c.Origin == "" {
		c.Origin = "http://127.0.0.1:8080"
	}
	if c.ReadTimeout == "" {
		c.ReadTimeout = "30s"
	}
	if c.WriteTimeout == "" {
		c.WriteTimeout = "60s"
	}
}
func (c *Config) Validate() error {
	_, port, err := net.SplitHostPort(c.Listen)
	if err != nil {
		return errors.New("listen must be host:port")
	}
	n, err := strconv.Atoi(port)
	if err != nil || n < 0 || n > 65535 {
		return errors.New("invalid listen port")
	}
	if !strings.HasPrefix(c.APIPrefix, "/") || strings.ContainsAny(c.APIPrefix, "?#{} ") || strings.Contains(c.APIPrefix, "..") {
		return errors.New("invalid apiPrefix")
	}
	u, err := url.Parse(c.Origin)
	if err != nil || u.Host == "" || c.Origin != u.Scheme+"://"+u.Host {
		return errors.New("origin must be scheme://host[:port]")
	}
	if u.Scheme != "https" && (u.Scheme != "http" || !httpx.LoopbackHost(u.Host)) {
		return errors.New("origin must use https unless its host is loopback")
	}
	for _, value := range []string{c.ReadTimeout, c.WriteTimeout} {
		d, err := time.ParseDuration(value)
		if err != nil || d <= 0 {
			return errors.New("timeouts must be positive durations")
		}
	}
	return nil
}

type Deps struct {
	Modules []httpapi.Module `json:"modules"`
}

type Server struct {
	cfg              Config
	modules          []httpapi.Module
	mux              *stdhttp.ServeMux
	mu               sync.Mutex
	started, stopped bool
	server           *stdhttp.Server
	cancel           context.CancelFunc
	address          string
	ready            chan struct{}
	stopOnce         sync.Once
	stopDone         chan struct{}
	stopErr          error
	streams          sync.WaitGroup
}

func init() { pluginkit.Register("transport/http", New) }
func New(c Config, d Deps) (*Server, error) {
	c.SetDefaults()
	if err := c.Validate(); err != nil {
		return nil, err
	}
	mux := stdhttp.NewServeMux()
	operations := map[string]bool{}
	// ServeMux panics on overlapping patterns. Convert startup errors, never crash a process.
	if err := mount(mux, strings.TrimRight(c.APIPrefix, "/"), c.Origin, d.Modules, operations); err != nil {
		return nil, err
	}
	return &Server{cfg: c, modules: d.Modules, mux: mux, ready: make(chan struct{}), stopDone: make(chan struct{})}, nil
}

// statusWriter records the response status for the access log. Unwrap keeps
// http.ResponseController (flush, deadlines) working through it.
type statusWriter struct {
	stdhttp.ResponseWriter
	status int
}

func (w *statusWriter) WriteHeader(code int) {
	if w.status == 0 {
		w.status = code
	}
	w.ResponseWriter.WriteHeader(code)
}
func (w *statusWriter) Write(b []byte) (int, error) {
	if w.status == 0 {
		w.status = stdhttp.StatusOK
	}
	return w.ResponseWriter.Write(b)
}
func (w *statusWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	c, rw, err := stdhttp.NewResponseController(w.ResponseWriter).Hijack()
	if err == nil {
		w.status = stdhttp.StatusSwitchingProtocols
	}
	return c, rw, err
}
func (w *statusWriter) Unwrap() stdhttp.ResponseWriter { return w.ResponseWriter }

// ReadFrom keeps the underlying writer's fast path (sendfile) for downloads.
func (w *statusWriter) ReadFrom(r io.Reader) (int64, error) {
	if w.status == 0 {
		w.status = stdhttp.StatusOK
	}
	if rf, ok := w.ResponseWriter.(io.ReaderFrom); ok {
		return rf.ReadFrom(r)
	}
	return io.Copy(struct{ io.Writer }{w.ResponseWriter}, r)
}

// logged writes one access line per request: operation, status and duration,
// never credentials, bodies or query strings.
func logged(operation string, next stdhttp.Handler) stdhttp.Handler {
	return stdhttp.HandlerFunc(func(w stdhttp.ResponseWriter, r *stdhttp.Request) {
		start := time.Now()
		sw := &statusWriter{ResponseWriter: w}
		next.ServeHTTP(sw, r)
		if sw.status == 0 {
			sw.status = stdhttp.StatusOK
		}
		// Successful reads (including the 4-second change polling) are debug
		// noise; writes and failures are what an operator looks for.
		level := slog.LevelInfo
		switch {
		case sw.status >= 500:
			level = slog.LevelError
		case r.Method == stdhttp.MethodGet && sw.status < 400:
			level = slog.LevelDebug
		}
		slog.Default().LogAttrs(r.Context(), level, "http request",
			slog.String("operation", operation), slog.String("method", r.Method), slog.String("path", r.URL.Path),
			slog.Int("status", sw.status), slog.Duration("duration", time.Since(start)))
	})
}

// guard applies the request envelope every route shares: no caching or
// sniffing, only the configured browser origin, and a custom header on
// cookie-authenticated writes so another site cannot forge them. External
// routes skip those two browser checks: they authenticate the caller
// themselves (for example by a signature) and keep the security headers.
func guard(origin string, external bool, next stdhttp.Handler) stdhttp.Handler {
	return stdhttp.HandlerFunc(func(w stdhttp.ResponseWriter, r *stdhttp.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Content-Security-Policy", "default-src 'self'; script-src 'unsafe-inline'; style-src 'unsafe-inline'; frame-ancestors 'none'")
		if external {
			next.ServeHTTP(w, r)
			return
		}
		if o := r.Header.Get("Origin"); o != "" && o != origin {
			httpx.Reject(w, 403, "origin_rejected", "请求来源不被允许")
			return
		}
		if r.Method != "GET" && r.Header.Get("Authorization") == "" && r.Header.Get("X-Taskloom-Request") != "1" {
			httpx.Reject(w, 403, "request_header_required", "浏览器写入须带 X-Taskloom-Request: 1 请求头")
			return
		}
		next.ServeHTTP(w, r)
	})
}

// ServeHTTP serves the mounted routes; the listener in Run uses the same mux.
func (s *Server) ServeHTTP(w stdhttp.ResponseWriter, r *stdhttp.Request) { s.mux.ServeHTTP(w, r) }

func mount(mux *stdhttp.ServeMux, prefix, origin string, modules []httpapi.Module, operations map[string]bool) (err error) {
	defer func() {
		if recover() != nil {
			err = errors.New("conflicting or invalid HTTP route")
		}
	}()
	for _, m := range modules {
		for _, route := range m.Routes() {
			if route.Operation == "" || operations[route.Operation] {
				return errors.New("missing or duplicate route operation")
			}
			if route.Handler == nil || !strings.HasPrefix(route.Path, "/") || strings.Contains(route.Path, "..") || strings.ContainsAny(route.Path, "?#") {
				return errors.New("invalid route")
			}
			switch route.Method {
			case "GET", "HEAD", "POST", "PUT", "PATCH", "DELETE", "OPTIONS":
			default:
				return errors.New("invalid route method")
			}
			operations[route.Operation] = true
			mux.Handle(route.Method+" "+prefix+route.Path, logged(route.Operation, guard(origin, route.External, route.Handler)))
		}
	}
	return nil
}
func (s *Server) Ready() <-chan struct{} { return s.ready }
func (s *Server) Address() string        { s.mu.Lock(); defer s.mu.Unlock(); return s.address }
func (s *Server) isStopped() bool        { s.mu.Lock(); defer s.mu.Unlock(); return s.stopped }

func (s *Server) Run(parent context.Context) (result error) {
	s.mu.Lock()
	if s.started {
		s.mu.Unlock()
		return errors.New("HTTP server already started")
	}
	s.started = true
	if s.stopped {
		s.mu.Unlock()
		return nil
	}
	ctx, cancel := context.WithCancel(parent)
	s.cancel = cancel
	s.mu.Unlock()
	defer cancel()
	defer func() {
		if s.isStopped() {
			<-s.stopDone
		}
	}()
	listener, err := (&net.ListenConfig{}).Listen(ctx, "tcp", s.cfg.Listen)
	if err != nil {
		if ctx.Err() != nil {
			return nil
		}
		return errors.New("HTTP listener could not start")
	}
	defer listener.Close()
	read, _ := time.ParseDuration(s.cfg.ReadTimeout)
	write, _ := time.ParseDuration(s.cfg.WriteTimeout)
	// Shutdown does not track hijacked connections. Register upgrade requests
	// under the same lock as Stop, and cancel them separately from ordinary HTTP.
	handler := stdhttp.HandlerFunc(func(w stdhttp.ResponseWriter, r *stdhttp.Request) {
		if websocket.IsWebSocketUpgrade(r) {
			s.mu.Lock()
			if s.stopped {
				s.mu.Unlock()
				w.WriteHeader(503)
				return
			}
			s.streams.Add(1)
			s.mu.Unlock()
			defer s.streams.Done()
			stream, done := context.WithCancel(r.Context())
			defer done()
			stop := context.AfterFunc(ctx, done)
			defer stop()
			r = r.WithContext(stream)
		}
		s.mux.ServeHTTP(w, r)
	})
	srv := &stdhttp.Server{Handler: handler, ReadTimeout: read, WriteTimeout: write, ReadHeaderTimeout: read,
		// Requests keep the Run context's values but not its cancellation: on
		// shutdown, in-flight requests finish (bounded by Stop's deadline) instead
		// of having their transactions cancelled mid-way.
		BaseContext: func(net.Listener) context.Context { return context.WithoutCancel(ctx) },
	}
	s.mu.Lock()
	if s.stopped || ctx.Err() != nil {
		s.mu.Unlock()
		return nil
	}
	s.server = srv
	s.address = listener.Addr().String()
	close(s.ready)
	s.mu.Unlock()
	served := make(chan struct{})
	defer close(served)
	go func() {
		select {
		case <-ctx.Done():
			shutdown, stop := context.WithTimeout(context.Background(), 10*time.Second)
			defer stop()
			_ = s.Stop(shutdown)
		case <-served:
		}
	}()
	err = srv.Serve(listener)
	if errors.Is(err, stdhttp.ErrServerClosed) {
		return nil
	}
	if err != nil {
		return errors.New("HTTP serving failed")
	}
	return nil
}

func (s *Server) Stop(ctx context.Context) error {
	s.stopOnce.Do(func() {
		s.mu.Lock()
		s.stopped = true
		srv := s.server
		cancel := s.cancel
		s.mu.Unlock()
		go func() {
			defer close(s.stopDone)
			if cancel != nil {
				cancel()
			}
			defer s.streams.Wait()
			// Drain first, then release Run: Shutdown stops accepting and waits for
			// in-flight requests; Close at the deadline cancels the rest.
			if srv != nil {
				err := srv.Shutdown(ctx)
				if err != nil {
					_ = srv.Close()
				}
				s.stopErr = err
			}
		}()
	})
	select {
	case <-s.stopDone:
		return s.stopErr
	case <-ctx.Done():
		return ctx.Err()
	}
}
