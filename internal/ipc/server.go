package ipc

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"os"
	"runtime"
	"strings"
	"sync"
	"time"
)

// Server exposes daemon control endpoints over a local Unix socket or Windows Named Pipe.
type Server struct {
	handler   Handler
	startedAt time.Time

	mu       sync.Mutex
	addr     string
	listener net.Listener
	httpSrv  *http.Server
}

// @description    Creates a local IPC server backed by handler.
//
// @param           handler  "daemon control implementation invoked by incoming requests"
//
// @return          *Server  "unstarted IPC server"
func NewServer(handler Handler) *Server {
	return &Server{
		handler:   handler,
		startedAt: time.Now(),
	}
}

// @description    Starts serving local IPC requests at addr in a background goroutine.
//
// @param           addr   "platform IPC address (Named Pipe or Unix socket path)"
//
// @return          error  "nil once listening, or a listener creation error"
func (s *Server) Start(addr string) error {
	ln, err := listen(addr)
	if err != nil {
		return err
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/health", s.handleHealth)
	mux.HandleFunc("POST /v1/repos/sync", s.handleSync)
	mux.HandleFunc("POST /v1/repos/resume", s.handleResume)
	mux.HandleFunc("POST /v1/reload", s.handleReload)

	srv := &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: 5 * time.Second,
	}

	s.mu.Lock()
	s.addr = addr
	s.listener = ln
	s.httpSrv = srv
	s.mu.Unlock()

	go func() {
		if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			slog.Warn("daemon IPC server stopped unexpectedly", "error", err)
		}
	}()
	return nil
}

// @description    Gracefully shuts down the local IPC server and removes Unix socket files.
//
// @param           ctx    "context bounding graceful HTTP shutdown"
//
// @return          error  "nil on success, or an error shutting down the server"
func (s *Server) Close(ctx context.Context) error {
	s.mu.Lock()
	srv := s.httpSrv
	addr := s.addr
	s.httpSrv = nil
	s.listener = nil
	s.mu.Unlock()

	var err error
	if srv != nil {
		err = srv.Shutdown(ctx)
		if errors.Is(err, context.DeadlineExceeded) {
			err = srv.Close()
		}
	}
	if runtime.GOOS != "windows" && addr != "" {
		_ = os.Remove(addr)
	}
	return err
}

func (s *Server) handleHealth(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, HealthResponse{
		OK:        true,
		PID:       os.Getpid(),
		StartedAt: s.startedAt,
	})
}

func (s *Server) handleSync(w http.ResponseWriter, r *http.Request) {
	var req RepoRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || strings.TrimSpace(req.Repo) == "" {
		writeJSON(w, http.StatusBadRequest, ActionResponse{OK: false, Message: "invalid repository request"})
		return
	}
	if err := s.handler.TriggerSync(req.Repo); err != nil {
		writeJSON(w, http.StatusNotFound, ActionResponse{OK: false, Message: err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, ActionResponse{OK: true})
}

func (s *Server) handleResume(w http.ResponseWriter, r *http.Request) {
	var req RepoRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || strings.TrimSpace(req.Repo) == "" {
		writeJSON(w, http.StatusBadRequest, ActionResponse{OK: false, Message: "invalid repository request"})
		return
	}
	if err := s.handler.ResumeRepo(req.Repo); err != nil {
		writeJSON(w, http.StatusNotFound, ActionResponse{OK: false, Message: err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, ActionResponse{OK: true})
}

func (s *Server) handleReload(w http.ResponseWriter, _ *http.Request) {
	s.handler.Reload()
	writeJSON(w, http.StatusOK, ActionResponse{OK: true})
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}
