// Copyright (C) 2026 the uploady authors.
//
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this file,
// You can obtain one at https://mozilla.org/MPL/2.0/.

// Package api serves the local status API.
//
// The API is unauthenticated and therefore only ever listens on a unix
// socket that is accessible to its owner, and optionally on a loopback TCP
// address. Its responses never contain credentials: destinations are
// reported with their parameters removed and error texts are scrubbed.
package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/November-Zulu/uploady/internal/engine"
	"github.com/November-Zulu/uploady/internal/journal"
	"github.com/November-Zulu/uploady/internal/manage"
	"github.com/November-Zulu/uploady/internal/remote"
)

// RequestHeader must be present on every request that changes something.
// Browsers do not let other sites send custom headers without permission,
// which protects the loopback listener against cross-site requests.
const RequestHeader = "X-Uploady-Request"

// Server serves the API of a running service.
type Server struct {
	eng *engine.Engine
	mgr *manage.Manager
	log *slog.Logger
	// OnRestart, if set before the server is used, is called to restart
	// the service instead of the manager's OnRestart.
	OnRestart func()

	srv       *http.Server
	listeners []net.Listener
	socket    string
	wg        sync.WaitGroup
}

// Start begins serving on the unix socket (unless empty or "off") and on
// the TCP address (unless empty). Requests that change anything are only
// accepted on the unix socket, whose file permissions are the access
// control; the TCP listener is read-only.
func Start(eng *engine.Engine, mgr *manage.Manager, socket, tcpAddr string, log *slog.Logger) (*Server, error) {
	s := &Server{eng: eng, mgr: mgr, log: log}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/health", s.handleHealth)
	mux.HandleFunc("GET /v1/status", s.handleStatus)
	mux.HandleFunc("GET /v1/history", s.handleHistory)
	mux.HandleFunc("POST /v1/reconcile", s.handleReconcile)
	mux.HandleFunc("POST /v1/retry", s.handleRetry)
	s.manageRoutes(mux)
	s.srv = &http.Server{
		Handler:           s.guard(mux),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       60 * time.Second,
		MaxHeaderBytes:    16 << 10,
	}

	if socket != "" && socket != "off" {
		l, err := listenUnix(socket)
		if err != nil {
			return nil, err
		}
		s.socket = socket
		s.listeners = append(s.listeners, l)
	}
	if tcpAddr != "" {
		l, err := net.Listen("tcp", tcpAddr)
		if err != nil {
			s.Close()
			return nil, fmt.Errorf("status API: %w", err)
		}
		s.listeners = append(s.listeners, l)
	}
	for _, l := range s.listeners {
		s.wg.Go(func() {
			if err := s.srv.Serve(l); err != nil && !errors.Is(err, http.ErrServerClosed) {
				log.Error("status API stopped", "address", l.Addr().String(), "error", err)
			}
		})
		log.Info("status API listening", "address", l.Addr().String())
	}
	return s, nil
}

func listenUnix(socket string) (net.Listener, error) {
	if err := os.MkdirAll(filepath.Dir(socket), 0o700); err != nil {
		return nil, fmt.Errorf("status API: %w", err)
	}
	// A socket file left behind by an earlier run would make the bind
	// fail. The journal lock guarantees that no other instance is serving
	// on it, so it is safe to remove - but only if it is a socket.
	if fi, err := os.Lstat(socket); err == nil {
		if fi.Mode()&os.ModeSocket == 0 {
			return nil, fmt.Errorf("status API: %s exists and is not a socket", socket)
		}
		if err := os.Remove(socket); err != nil {
			return nil, fmt.Errorf("status API: %w", err)
		}
	}
	l, err := net.Listen("unix", socket)
	if err != nil {
		return nil, fmt.Errorf("status API: %w (unix socket paths are limited to about 100 characters; set service.status_socket to a shorter path)", err)
	}
	if err := os.Chmod(socket, 0o600); err != nil {
		_ = l.Close()
		return nil, fmt.Errorf("status API: %w", err)
	}
	return l, nil
}

// Addrs returns the addresses the server is listening on.
func (s *Server) Addrs() []net.Addr {
	addrs := make([]net.Addr, len(s.listeners))
	for i, l := range s.listeners {
		addrs[i] = l.Addr()
	}
	return addrs
}

// Close stops the server.
func (s *Server) Close() {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_ = s.srv.Shutdown(ctx)
	_ = s.srv.Close()
	s.wg.Wait()
	if s.socket != "" {
		_ = os.Remove(s.socket)
	}
}

// onLoopback lists what is served on the loopback TCP listener: the state
// of the service, for monitoring. Anybody on this machine can reach a
// loopback port, so nothing is served there that changes anything, that
// uses the saved connections (browsing a server does), or that describes
// more than the status does. Everything else is on the unix socket, which
// belongs to the user running the service.
var onLoopback = map[string]bool{
	"/v1/health":  true,
	"/v1/status":  true,
	"/v1/history": true,
	"/v1/events":  true,
}

// guard rejects requests that could have been forged by a web page, and
// requests on the loopback listener for anything but the status.
func (s *Server) guard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, isTCP := r.Context().Value(http.LocalAddrContextKey).(*net.TCPAddr)
		if isTCP {
			// Guard against DNS rebinding: the Host must be a loopback
			// name, not an arbitrary domain resolving to 127.0.0.1.
			host, _, err := net.SplitHostPort(r.Host)
			if err != nil {
				host = r.Host
			}
			host = strings.TrimSuffix(strings.TrimPrefix(host, "["), "]") // "[::1]" without a port
			if ip := net.ParseIP(host); host != "localhost" && (ip == nil || !ip.IsLoopback()) {
				writeError(w, http.StatusForbidden, "forbidden host")
				return
			}
		}
		if r.Method != http.MethodGet && r.Header.Get(RequestHeader) == "" {
			writeError(w, http.StatusForbidden, "missing "+RequestHeader+" header")
			return
		}
		if isTCP && (r.Method != http.MethodGet || !onLoopback[r.URL.Path]) {
			writeError(w, http.StatusForbidden, "only the status of the service is available on this address; everything else is on the unix socket")
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		next.ServeHTTP(w, r)
	})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	_ = enc.Encode(v)
}

func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}

// Health is the response of /v1/health.
type Health struct {
	Status  string   `json:"status"`
	Reasons []string `json:"reasons,omitempty"`
}

// status returns the status of the engine, completed with what the engine
// does not know about: whether the saved connections can be used.
func (s *Server) status() engine.Status {
	st := s.eng.Status()
	if problem := remote.ConnectionsProblem(); problem != "" {
		st.Healthy = false
		st.Reasons = append(st.Reasons, "saved servers cannot be unlocked: "+problem)
	}
	return st
}

func (s *Server) handleHealth(w http.ResponseWriter, _ *http.Request) {
	st := s.status()
	if st.Healthy {
		writeJSON(w, http.StatusOK, Health{Status: "ok"})
		return
	}
	writeJSON(w, http.StatusServiceUnavailable, Health{Status: "degraded", Reasons: st.Reasons})
}

func (s *Server) handleStatus(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, s.status())
}

func (s *Server) handleHistory(w http.ResponseWriter, r *http.Request) {
	limit := 50
	if v := r.URL.Query().Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > 10000 {
			writeError(w, http.StatusBadRequest, "limit must be between 1 and 10000")
			return
		}
		limit = n
	}
	records, err := s.eng.History(limit)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "could not read history")
		return
	}
	if records == nil {
		records = []*journal.Record{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"transfers": records})
}

func (s *Server) handleReconcile(w http.ResponseWriter, r *http.Request) {
	if err := s.eng.Reconcile(r.URL.Query().Get("inbox")); err != nil {
		writeError(w, http.StatusNotFound, err.Error())
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]string{"result": "reconciliation scheduled"})
}

func (s *Server) handleRetry(w http.ResponseWriter, r *http.Request) {
	n, err := s.eng.RetryNow(r.URL.Query().Get("inbox"))
	if err != nil {
		writeError(w, http.StatusNotFound, err.Error())
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]any{"result": "retry scheduled", "files": n})
}
