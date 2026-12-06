package api

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"

	"github.com/rendicott/marble/internal/session"
)

// handleSessionTrim serves GET and POST /api/sessions/{id}/trim.
// GET is a dry-run preview and does not take the turn lock. POST applies
// unless dry_run is set. The path is not in isPublicPath, same as
// overage-rescue and fork: when OAuth is on, only an operator session can call it.
func (s *Server) handleSessionTrim(w http.ResponseWriter, r *http.Request, id string) {
	opts := session.TrimOpts{}
	switch r.Method {
	case http.MethodGet:
		opts.DryRun = true
	case http.MethodPost:
		var req struct {
			DryRun    bool `json:"dry_run"`
			KeepLast  int  `json:"keep_last"`
			Summarize bool `json:"summarize"`
		}
		if r.Body != nil && r.ContentLength != 0 {
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil && !errors.Is(err, io.EOF) {
				http.Error(w, "bad json", http.StatusBadRequest)
				return
			}
		}
		opts.DryRun = req.DryRun
		opts.KeepLast = req.KeepLast
		opts.Summarize = req.Summarize
	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if s.Registry == nil {
		http.Error(w, "session not found", http.StatusNotFound)
		return
	}
	res, err := s.Registry.Trim(id, opts)
	if err != nil {
		if session.IsBusy(err) {
			http.Error(w, "session busy", http.StatusConflict)
			return
		}
		msg := err.Error()
		switch {
		case strings.Contains(msg, "not found"):
			http.Error(w, "session not found", http.StatusNotFound)
		case strings.Contains(msg, "closed"):
			http.Error(w, "session is closed", http.StatusBadRequest)
		default:
			http.Error(w, msg, http.StatusInternalServerError)
		}
		return
	}
	writeJSON(w, http.StatusOK, res)
}
