package api

import (
	"net/http"
)

func (s *Server) handleSessionQueue(w http.ResponseWriter, r *http.Request, id string) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if s.Registry == nil {
		http.Error(w, "unavailable", http.StatusServiceUnavailable)
		return
	}
	items, err := s.Registry.ListQueued(id)
	if err != nil {
		http.Error(w, "session not found", http.StatusNotFound)
		return
	}
	writeJSON(w, http.StatusOK, map[string]interface{}{
		"queue": items,
		"count": len(items),
	})
}

func (s *Server) handleSessionQueueCancel(w http.ResponseWriter, r *http.Request, id, queueID string) {
	if r.Method != http.MethodDelete && r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if s.Registry == nil {
		http.Error(w, "unavailable", http.StatusServiceUnavailable)
		return
	}
	if err := s.Registry.CancelQueued(id, queueID); err != nil {
		if err.Error() == "session not found" {
			http.Error(w, "session not found", http.StatusNotFound)
			return
		}
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "cancelled", "id": queueID})
}
