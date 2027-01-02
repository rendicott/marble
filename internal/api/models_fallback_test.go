package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/rendicott/marble/internal/db"
)

func TestFallbackChainAPIRoundTrip(t *testing.T) {
	reg, _, d := trimRegistry(t)
	now := db.UTCNow()
	row := db.ModelCatalogRow{
		ID: "backup", DisplayName: "Backup", Model: "backup-m", Kind: "chat",
		ContextLimit: 10000, MaxOutput: 1000, CapTools: true, Enabled: true,
		CreatedAt: now, UpdatedAt: now,
	}
	if err := db.ValidateModelCatalog(&row, 512); err != nil {
		t.Fatal(err)
	}
	if err := d.InsertModelCatalog(row); err != nil {
		t.Fatal(err)
	}
	srv := &Server{Registry: reg}

	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPut, "/api/models/fallback", strings.NewReader(`{"chain":["backup","process"]}`))
	srv.handleModels(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("put status %d %s", w.Code, w.Body.String())
	}

	w = httptest.NewRecorder()
	srv.handleModels(w, httptest.NewRequest(http.MethodGet, "/api/models/fallback", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("get status %d %s", w.Code, w.Body.String())
	}
	var body struct {
		Chain []string `json:"fallback_chain"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if len(body.Chain) != 2 || body.Chain[0] != "backup" || body.Chain[1] != "process" {
		t.Fatalf("chain %+v", body.Chain)
	}

	w = httptest.NewRecorder()
	srv.handleModels(w, httptest.NewRequest(http.MethodGet, "/api/models", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("list status %d %s", w.Code, w.Body.String())
	}
	var listed struct {
		Chain []string `json:"fallback_chain"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &listed); err != nil {
		t.Fatal(err)
	}
	if len(listed.Chain) != 2 {
		t.Fatalf("list chain %+v", listed.Chain)
	}
}
