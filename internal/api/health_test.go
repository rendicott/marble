package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/rendicott/marble/internal/config"
	"github.com/rendicott/marble/internal/model"
)

func TestHealthReportsCachedModelOK(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/models" {
			<-r.Context().Done()
			return
		}
		if r.URL.Path == "/v1/chat/completions" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"pong"},"finish_reason":"stop"}]}`))
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()

	client := model.New(srv.URL+"/v1", "m", 16, "", 0)
	client.ProbeTimeout = 40 * time.Millisecond
	s := &Server{Cfg: config.Config{Model: "m", BaseURL: srv.URL + "/v1"}, Client: client, Mux: http.NewServeMux()}
	s.routes()

	rr := httptest.NewRecorder()
	s.Handler().ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/api/health", nil))
	if rr.Code != 200 {
		t.Fatal(rr.Code)
	}
	var body map[string]any
	if err := json.Unmarshal(rr.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body["model_ok"] != true {
		t.Fatalf("hanging /models with working chat should stay model_ok: %s", rr.Body.String())
	}

	client.MarkUnhealthy(nil)
	rr2 := httptest.NewRecorder()
	s.Handler().ServeHTTP(rr2, httptest.NewRequest(http.MethodGet, "/api/health", nil))
	var body2 map[string]any
	if err := json.Unmarshal(rr2.Body.Bytes(), &body2); err != nil {
		t.Fatal(err)
	}
	if body2["model_ok"] != false {
		t.Fatalf("cached unhealthy should surface: %s", rr2.Body.String())
	}
}
