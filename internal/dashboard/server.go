package dashboard

import (
	"context"
	"embed"
	"encoding/json"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"time"
)

//go:embed static/index.html
var staticFS embed.FS

// Server is an HTTP server that serves the dashboard and SSE log stream.
type Server struct {
	hub       *Hub
	addr      string
	authToken string
}

// NewServer creates a new dashboard server. When authToken is non-empty, all routes
// require a matching token; when empty, callers are responsible for binding to a
// loopback interface (see app.StartDashboard) so the stream is never exposed unauthenticated.
func NewServer(hub *Hub, addr, authToken string) *Server {
	return &Server{
		hub:       hub,
		addr:      addr,
		authToken: authToken,
	}
}

// handler builds the full request handler: the route mux wrapped in token auth.
func (s *Server) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/", s.handleIndex)
	mux.HandleFunc("/events", s.handleEvents)
	return authMiddleware(s.authToken, mux)
}

// ListenAndServe binds and serves the dashboard until cancellation.
func (s *Server) ListenAndServe(ctx context.Context) error {
	listener, err := s.Listen(ctx)
	if err != nil {
		return err
	}
	return s.Serve(ctx, listener)
}

// Listen binds the configured address and returns the listener to be served.
func (s *Server) Listen(ctx context.Context) (net.Listener, error) {
	var config net.ListenConfig
	listener, err := config.Listen(ctx, "tcp", s.addr)
	if err != nil {
		return nil, fmt.Errorf("listen dashboard: %w", err)
	}
	return listener, nil
}

// Serve owns listener and shuts it down when ctx is canceled.
func (s *Server) Serve(ctx context.Context, listener net.Listener) error {
	srv := &http.Server{Handler: s.handler(), ReadHeaderTimeout: 5 * time.Second}
	done := make(chan struct{})
	defer close(done)
	//nolint:gosec // shutdown needs a fresh context after cancellation
	go func() {
		select {
		case <-ctx.Done():
			shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_ = srv.Shutdown(shutdownCtx)
		case <-done:
		}
	}()
	slog.Info("dashboard: starting server", "addr", listener.Addr().String())
	if err := srv.Serve(listener); err != nil && err != http.ErrServerClosed {
		return fmt.Errorf("serve dashboard: %w", err)
	}
	return nil
}

func (s *Server) handleIndex(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}
	data, err := staticFS.ReadFile("static/index.html")
	if err != nil {
		http.Error(w, "Failed to read index.html", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html")
	_, _ = w.Write(data)
}

func (s *Server) handleEvents(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "Streaming unsupported", http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")

	sub, backlog := s.hub.Subscribe()
	defer s.hub.Unsubscribe(sub)

	// Send backlog first
	for _, entry := range backlog {
		if err := sendSSE(w, flusher, entry); err != nil {
			return
		}
	}

	// Stream live entries
	for {
		select {
		case <-r.Context().Done():
			return
		case entry, ok := <-sub:
			if !ok {
				return
			}
			if err := sendSSE(w, flusher, entry); err != nil {
				return
			}
		}
	}
}

// authMiddleware guards the dashboard with token-based auth, mirroring the gateway
// dashboard pattern (internal/gateway/dash.AuthMiddleware). It is reimplemented here
// rather than imported because internal/gateway/dash imports this package, so importing
// it back would create a cycle. A token may be supplied via the
// "Authorization: Bearer <token>" header, a "token" query parameter, or a "gobot_token"
// cookie. When token is empty, requests are allowed and the caller is expected to bind
// the server to a loopback interface only.
func authMiddleware(token string, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if token == "" {
			next.ServeHTTP(w, r)
			return
		}

		provided := ""
		if authHeader := r.Header.Get("Authorization"); strings.HasPrefix(authHeader, "Bearer ") {
			provided = strings.TrimPrefix(authHeader, "Bearer ")
		} else {
			provided = r.URL.Query().Get("token")
		}

		if provided != token {
			if cookie, err := r.Cookie("gobot_token"); err == nil {
				provided = cookie.Value
			}
		}

		if provided != token {
			slog.Warn("dashboard: unauthorized access attempt", "remote_addr", r.RemoteAddr) //nolint:gosec // G706: remote_addr is safe to log
			http.Error(w, "Unauthorized", http.StatusUnauthorized)
			return
		}

		next.ServeHTTP(w, r)
	})
}

func sendSSE(w http.ResponseWriter, flusher http.Flusher, entry *LogEntry) error {
	data, err := json.Marshal(entry)
	if err != nil {
		return fmt.Errorf("marshal entry: %w", err)
	}
	if _, err := fmt.Fprintf(w, "data: %s\n\n", data); err != nil {
		return fmt.Errorf("write data: %w", err)
	}
	flusher.Flush()
	return nil
}
