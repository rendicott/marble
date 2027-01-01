package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/rendicott/marble/internal/browser"
	"github.com/rendicott/marble/internal/db"
	"github.com/rendicott/marble/internal/session"
)

func TestPaymentSettingsRedactsPAN(t *testing.T) {
	mem := t.TempDir()
	d, err := db.Open(mem)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.Close() })
	cfg := browser.DefaultConfig()
	cfg.Enabled = true
	mgr := browser.NewManager(mem, cfg)
	mgr.SafeStorage = func() (string, bool, error) { return "peanuts", false, nil }
	s := &Server{
		Registry: session.NewRegistry(nil, nil, d, "", ""),
		Browser:  mgr,
	}
	pan := "4242424242424242"
	body := `{"action":"upsert","id":"russell","label":"Russell","pan":"` + pan + `","cvv":"123","card_expiry":"12/30"}`
	req := httptest.NewRequest(http.MethodPut, "/api/settings/payment", strings.NewReader(body))
	rr := httptest.NewRecorder()
	s.handlePaymentSettings(rr, req)
	if rr.Code != 200 {
		t.Fatalf("PUT %d %s", rr.Code, rr.Body.String())
	}
	if strings.Contains(rr.Body.String(), pan) {
		t.Fatalf("PUT leaked PAN: %s", rr.Body.String())
	}
	req = httptest.NewRequest(http.MethodGet, "/api/settings/payment", nil)
	rr = httptest.NewRecorder()
	s.handlePaymentSettings(rr, req)
	if rr.Code != 200 {
		t.Fatalf("GET %d %s", rr.Code, rr.Body.String())
	}
	if strings.Contains(rr.Body.String(), pan) {
		t.Fatalf("GET leaked PAN: %s", rr.Body.String())
	}
	var out map[string]interface{}
	if err := json.Unmarshal(rr.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if out["allowlist"] == nil {
		t.Fatal("missing allowlist")
	}
	req = httptest.NewRequest(http.MethodPut, "/api/settings/payment", strings.NewReader(`{"action":"delete","id":"russell"}`))
	rr = httptest.NewRecorder()
	s.handlePaymentSettings(rr, req)
	if rr.Code != 200 {
		t.Fatalf("delete %d %s", rr.Code, rr.Body.String())
	}
	if mgr.PaymentSecretPresent("russell", "pan") {
		t.Fatal("delete must drop vault entries")
	}
}
