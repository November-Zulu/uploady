// Copyright (C) 2026 the uploady authors.
//
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this file,
// You can obtain one at https://mozilla.org/MPL/2.0/.

package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/November-Zulu/uploady/internal/engine"
	"github.com/November-Zulu/uploady/internal/manage"
	"github.com/November-Zulu/uploady/internal/redact"
	"github.com/November-Zulu/uploady/internal/remote"
)

// manageRoutes registers the endpoints that configure the service.
func (s *Server) manageRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /v1/events", s.handleEvents)

	mux.HandleFunc("GET /v1/inboxes", s.handleListPairs)
	mux.HandleFunc("POST /v1/inboxes", s.handleAddPair)
	mux.HandleFunc("GET /v1/inboxes/{name}", s.handleGetPair)
	mux.HandleFunc("PATCH /v1/inboxes/{name}", s.handleUpdatePair)
	mux.HandleFunc("DELETE /v1/inboxes/{name}", s.handleRemovePair)
	mux.HandleFunc("POST /v1/inboxes/{name}/pause", s.handlePause(true))
	mux.HandleFunc("POST /v1/inboxes/{name}/resume", s.handlePause(false))
	mux.HandleFunc("POST /v1/inboxes/{name}/reconcile", s.handlePairReconcile)
	mux.HandleFunc("POST /v1/inboxes/{name}/retry", s.handlePairRetry)
	mux.HandleFunc("POST /v1/pause", s.handlePause(true))
	mux.HandleFunc("POST /v1/resume", s.handlePause(false))

	mux.HandleFunc("GET /v1/settings", s.handleGetSettings)
	mux.HandleFunc("PATCH /v1/settings", s.handleUpdateSettings)

	mux.HandleFunc("GET /v1/remotes", s.handleListRemotes)
	mux.HandleFunc("POST /v1/remotes", s.handleCreateRemote)
	mux.HandleFunc("POST /v1/remotes/test", s.handleTryRemote)
	mux.HandleFunc("GET /v1/remotes/{name}", s.handleGetRemote)
	mux.HandleFunc("PATCH /v1/remotes/{name}", s.handleUpdateRemote)
	mux.HandleFunc("DELETE /v1/remotes/{name}", s.handleDeleteRemote)
	mux.HandleFunc("POST /v1/remotes/{name}/test", s.handleTestRemote)
	mux.HandleFunc("GET /v1/remotes/{name}/folders", s.handleListFolders)
	mux.HandleFunc("POST /v1/remotes/{name}/folders", s.handleMakeFolder)

	mux.HandleFunc("GET /v1/attention", s.handleAttention)
	mux.HandleFunc("POST /v1/attention/resolve", s.handleResolve)
	mux.HandleFunc("GET /v1/permissions", s.handlePermissions)
	mux.HandleFunc("POST /v1/service/restart", s.handleRestart)
}

// decode reads the JSON body of a request into v. An empty body leaves v as
// it is.
func decode(w http.ResponseWriter, r *http.Request, v any) bool {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1<<20))
	if err != nil {
		writeError(w, http.StatusRequestEntityTooLarge, "request body too large")
		return false
	}
	if len(body) == 0 {
		return true
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON: "+err.Error())
		return false
	}
	return true
}

// fail writes the response for an error of the management layer.
func (s *Server) fail(w http.ResponseWriter, err error) {
	var reqErr *manage.Error
	switch {
	case errors.As(err, &reqErr):
		status := http.StatusBadRequest
		if reqErr.NotFound {
			status = http.StatusNotFound
		} else if reqErr.Conflict {
			status = http.StatusConflict
		}
		writeJSON(w, status, map[string]any{"error": reqErr.Error(), "problems": reqErr.Problems})
	case errors.Is(err, engine.ErrUnknownInbox), errors.Is(err, remote.ErrNoConnection):
		writeError(w, http.StatusNotFound, err.Error())
	case errors.Is(err, remote.ErrConnectionExists):
		writeError(w, http.StatusConflict, err.Error())
	default:
		s.log.Error("API request failed", "error", err)
		writeError(w, http.StatusInternalServerError, redact.String(err.Error()))
	}
}

func (s *Server) handleListPairs(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"inboxes": s.mgr.Pairs()})
}

func (s *Server) handleGetPair(w http.ResponseWriter, r *http.Request) {
	pair, err := s.mgr.Pair(r.PathValue("name"))
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, pair)
}

func (s *Server) handleAddPair(w http.ResponseWriter, r *http.Request) {
	var req manage.PairRequest
	if !decode(w, r, &req) {
		return
	}
	if r.URL.Query().Get("dry_run") == "true" {
		req.DryRun = true
	}
	result, err := s.mgr.AddPair(r.Context(), req)
	if err != nil {
		s.fail(w, err)
		return
	}
	status := http.StatusCreated
	if req.DryRun {
		status = http.StatusOK
	}
	writeJSON(w, status, result)
}

func (s *Server) handleUpdatePair(w http.ResponseWriter, r *http.Request) {
	var patch manage.PairPatch
	if !decode(w, r, &patch) {
		return
	}
	result, err := s.mgr.UpdatePair(r.Context(), r.PathValue("name"), patch)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, result)
}

func (s *Server) handleRemovePair(w http.ResponseWriter, r *http.Request) {
	removal, err := s.mgr.RemovePair(r.Context(), r.PathValue("name"))
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"result": "removed", "leftover": removal.Leftover})
}

// handlePause pauses or resumes the pair named in the path, or all pairs
// when the path names none.
func (s *Server) handlePause(paused bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if err := s.mgr.SetPaused(r.Context(), r.PathValue("name"), paused); err != nil {
			s.fail(w, err)
			return
		}
		result := "resumed"
		if paused {
			result = "paused"
		}
		writeJSON(w, http.StatusOK, map[string]string{"result": result})
	}
}

func (s *Server) handlePairReconcile(w http.ResponseWriter, r *http.Request) {
	if err := s.eng.Reconcile(r.PathValue("name")); err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]string{"result": "reconciliation scheduled"})
}

func (s *Server) handlePairRetry(w http.ResponseWriter, r *http.Request) {
	n, err := s.eng.RetryNow(r.PathValue("name"))
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]any{"result": "retry scheduled", "files": n})
}

func (s *Server) handleGetSettings(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"settings": s.mgr.Settings(), "setting_keys": manage.SettingKeys()})
}

func (s *Server) handleUpdateSettings(w http.ResponseWriter, r *http.Request) {
	var patch manage.SettingsPatch
	if !decode(w, r, &patch) {
		return
	}
	result, err := s.mgr.UpdateSettings(r.Context(), patch)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, result)
}

func (s *Server) handleListRemotes(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"remotes":   remote.Connections(),
		"types":     []string{remote.TypeSMB},
		"encrypted": remote.ConnectionsEncrypted(),
		"problem":   remote.ConnectionsProblem(),
	})
}

func (s *Server) handleGetRemote(w http.ResponseWriter, r *http.Request) {
	conn, err := remote.GetConnection(r.PathValue("name"))
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"remote": conn, "used_by": emptyIfNil(s.mgr.PairsUsing(conn.Name))})
}

// remoteRequest is the body of the requests that create, change or try a
// connection. Only SMB connections can be created.
type remoteRequest struct {
	Type string `json:"type"`
	remote.SMBParams
}

func (s *Server) decodeRemote(w http.ResponseWriter, r *http.Request) (remote.SMBParams, bool) {
	var req remoteRequest
	if !decode(w, r, &req) {
		return remote.SMBParams{}, false
	}
	if req.Type != "" && req.Type != remote.TypeSMB {
		writeError(w, http.StatusBadRequest, fmt.Sprintf("connections of type %q cannot be created here; supported: %s", req.Type, remote.TypeSMB))
		return remote.SMBParams{}, false
	}
	return req.SMBParams, true
}

func (s *Server) handleCreateRemote(w http.ResponseWriter, r *http.Request) {
	params, ok := s.decodeRemote(w, r)
	if !ok {
		return
	}
	if err := remote.CreateSMB(r.Context(), params); err != nil {
		s.failRemote(w, err)
		return
	}
	conn, _ := remote.GetConnection(params.Name)
	s.log.Info("connection created", "connection", params.Name, "type", remote.TypeSMB, "host", params.Host)
	writeJSON(w, http.StatusCreated, map[string]any{"remote": conn})
}

func (s *Server) handleUpdateRemote(w http.ResponseWriter, r *http.Request) {
	params, ok := s.decodeRemote(w, r)
	if !ok {
		return
	}
	name := r.PathValue("name")
	if err := remote.UpdateSMB(r.Context(), name, params); err != nil {
		s.failRemote(w, err)
		return
	}
	conn, _ := remote.GetConnection(name)
	s.log.Info("connection changed", "connection", name)
	writeJSON(w, http.StatusOK, map[string]any{"remote": conn})
}

func (s *Server) handleDeleteRemote(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if users := s.mgr.PairsUsing(name); len(users) > 0 {
		writeJSON(w, http.StatusConflict, map[string]any{
			"error":   fmt.Sprintf("connection %q is used by %d pair(s); remove them first", name, len(users)),
			"used_by": users,
		})
		return
	}
	if err := remote.DeleteConnection(name); err != nil {
		s.failRemote(w, err)
		return
	}
	s.log.Info("connection removed", "connection", name)
	writeJSON(w, http.StatusOK, map[string]string{"result": "removed"})
}

// handleTryRemote tests connection settings that are not saved.
func (s *Server) handleTryRemote(w http.ResponseWriter, r *http.Request) {
	params, ok := s.decodeRemote(w, r)
	if !ok {
		return
	}
	shares, err := remote.TrySMB(r.Context(), params)
	if err != nil {
		writeJSON(w, http.StatusOK, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "folders": shares})
}

// handleTestRemote tests a saved connection.
func (s *Server) handleTestRemote(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if _, err := remote.GetConnection(name); err != nil {
		s.failRemote(w, err)
		return
	}
	folders, err := remote.ListFolders(r.Context(), name, "")
	if err != nil {
		writeJSON(w, http.StatusOK, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "folders": folders})
}

func (s *Server) handleListFolders(w http.ResponseWriter, r *http.Request) {
	path := r.URL.Query().Get("path")
	folders, err := remote.ListFolders(r.Context(), r.PathValue("name"), path)
	if err != nil {
		s.failRemote(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"path": path, "folders": folders})
}

func (s *Server) handleMakeFolder(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Path string `json:"path"`
	}
	if !decode(w, r, &req) {
		return
	}
	if err := remote.MakeFolder(r.Context(), r.PathValue("name"), req.Path); err != nil {
		s.failRemote(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]string{"result": "created", "path": req.Path})
}

// failRemote writes the response for an error from the connections. What
// is not a missing or existing connection is a problem with the request or
// with the server it names, not with the service.
func (s *Server) failRemote(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, remote.ErrNoConnection):
		writeError(w, http.StatusNotFound, err.Error())
	case errors.Is(err, remote.ErrConnectionExists), errors.Is(err, remote.ErrConnectionsLocked):
		writeError(w, http.StatusConflict, err.Error())
	default:
		writeError(w, http.StatusBadRequest, redact.String(err.Error()))
	}
}

func (s *Server) handleAttention(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"items": s.mgr.Attention()})
}

func (s *Server) handleResolve(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ID     string `json:"id"`
		Action string `json:"action"`
	}
	if !decode(w, r, &req) {
		return
	}
	resolution, err := s.mgr.Resolve(req.ID, req.Action)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, resolution)
}

func (s *Server) handlePermissions(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, s.mgr.Permissions())
}

func (s *Server) handleRestart(w http.ResponseWriter, _ *http.Request) {
	restart := s.OnRestart
	if restart == nil && s.mgr != nil {
		restart = s.mgr.OnRestart
	}
	if restart == nil {
		writeError(w, http.StatusNotImplemented, "this service cannot restart itself")
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]string{"result": "restarting; transfers in flight finish first"})
	go func() {
		time.Sleep(200 * time.Millisecond) // let the response out
		restart()
	}()
}

// handleEvents streams the status of the service as server-sent events: a
// snapshot at once, then another whenever something changes (at most a few
// per second), and once a second while transfers are running, so that
// progress moves.
func (s *Server) handleEvents(w http.ResponseWriter, r *http.Request) {
	controller := http.NewResponseController(w)
	// The server's write timeout is for ordinary requests; a stream stays
	// open.
	_ = controller.SetWriteDeadline(time.Time{})
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Connection", "keep-alive")
	w.WriteHeader(http.StatusOK)

	const minInterval = 300 * time.Millisecond
	heartbeat := time.NewTicker(15 * time.Second)
	defer heartbeat.Stop()
	for {
		changed := s.eng.Changed()
		st := s.status()
		data, err := json.Marshal(st)
		if err != nil {
			return
		}
		if _, err := fmt.Fprintf(w, "event: status\ndata: %s\n\n", data); err != nil {
			return
		}
		if err := controller.Flush(); err != nil {
			return
		}
		// Do not send more often than the client can use.
		select {
		case <-r.Context().Done():
			return
		case <-time.After(minInterval):
		}
		var progress <-chan time.Time
		if st.Totals.Active > 0 {
			progress = time.After(time.Second - minInterval)
		}
	wait:
		for {
			select {
			case <-r.Context().Done():
				return
			case <-changed:
				break wait
			case <-progress:
				break wait
			case <-heartbeat.C:
				if _, err := io.WriteString(w, ": keep-alive\n\n"); err != nil {
					return
				}
				if err := controller.Flush(); err != nil {
					return
				}
			}
		}
	}
}

func emptyIfNil(list []string) []string {
	if list == nil {
		return []string{}
	}
	return list
}
