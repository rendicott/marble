package api

import (
	"encoding/json"
	"net/http"
	"strings"

	"github.com/rendicott/marble/internal/auth"
	"github.com/rendicott/marble/internal/session"
)

// handleSessionFork serves POST /api/sessions/{id}/fork.
// Empty content is allowed: the new session is created and no turn starts.
func (s *Server) handleSessionFork(w http.ResponseWriter, r *http.Request, id string) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var body struct {
		Content       string   `json:"content"`
		AttachmentIDs []string `json:"attachment_ids"`
		AgentPresetID string   `json:"agent_preset_id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		http.Error(w, "bad json", http.StatusBadRequest)
		return
	}
	if s.Registry == nil {
		http.Error(w, "session not found", http.StatusNotFound)
		return
	}
	var actor *session.Actor
	if u := auth.UserFromContext(r.Context()); u != nil {
		actor = &session.Actor{Email: u.Email, Name: u.Name, Sub: u.Sub}
	}
	opts := session.TurnOpts{AgentPresetID: strings.TrimSpace(body.AgentPresetID)}
	sum, err := s.Registry.Fork(id, body.Content, actor, body.AttachmentIDs, opts)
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
			http.Error(w, msg, http.StatusBadRequest)
		}
		return
	}
	writeJSON(w, http.StatusCreated, map[string]interface{}{"session": sum})
}
