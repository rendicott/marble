package api

import (
	"encoding/json"
	"net/http"
	"strings"

	"github.com/rendicott/marble/internal/auth"
	"github.com/rendicott/marble/internal/browser"
	"github.com/rendicott/marble/internal/db"
)

// handlePaymentSettings serves GET/PUT /api/settings/payment.
// GET returns redacted profiles + allowlist. PUT upserts/deletes profiles and allowlist.
// PAN/CVV never leave the vault; they are accepted on write only.
func (s *Server) handlePaymentSettings(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		s.paymentSettingsGet(w, r)
	case http.MethodPut, http.MethodPost:
		s.paymentSettingsPut(w, r)
	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

func (s *Server) paymentSettingsGet(w http.ResponseWriter, r *http.Request) {
	sqldb := s.Registry.DB()
	if sqldb == nil || !sqldb.Writable() {
		http.Error(w, "database not writable", http.StatusServiceUnavailable)
		return
	}
	rows, err := sqldb.ListPaymentProfiles()
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	mgr := s.browserManager()
	profiles := make([]map[string]interface{}, 0, len(rows))
	for _, p := range rows {
		profiles = append(profiles, paymentProfilePublic(p, mgr))
	}
	allow := browser.ParsePaymentAllowlist(sqldb.PaymentAllowlistJSON())
	custom := strings.TrimSpace(sqldb.PaymentAllowlistJSON()) != ""
	keySource := ""
	if mgr != nil {
		keySource = mgr.PaymentKeySource()
	}
	u := auth.UserFromContext(r.Context())
	auth.LogAction("settings_payment_list", "count="+itoa(len(profiles)), u)
	writeJSON(w, http.StatusOK, map[string]interface{}{
		"profiles":          profiles,
		"allowlist":         allow,
		"allowlist_custom":  custom,
		"default_allowlist": browser.DefaultPaymentAllowlist(),
		"key_source":        keySource,
		"security": map[string]interface{}{
			"pan_never_displayed": true,
			"vault":               "oscrypt (same backend as browser_credentials; keys payment:<id>:pan|cvv)",
			"note":                "Marble checks WHERE the number goes, not WHAT the page will do with it. Confirm every charge. Virtual cards are recommended.",
		},
	})
}

func paymentProfilePublic(p db.PaymentProfile, mgr *browser.Manager) map[string]interface{} {
	pan, cvv := false, false
	if mgr != nil {
		pan = mgr.PaymentSecretPresent(p.ID, "pan")
		cvv = mgr.PaymentSecretPresent(p.ID, "cvv")
	}
	addr := json.RawMessage(p.BillingAddress)
	if len(addr) == 0 {
		addr = json.RawMessage(`{}`)
	}
	vault := ""
	if pan {
		vault = "stored ✓ vault"
	}
	return map[string]interface{}{
		"id": p.ID, "label": p.Label, "holder_name": p.HolderName, "email": p.Email, "phone": p.Phone,
		"billing_address": addr, "card_brand": p.CardBrand, "card_last4": p.CardLast4, "card_expiry": p.CardExpiry,
		"created_at": p.CreatedAt, "updated_at": p.UpdatedAt,
		"pan_present": pan, "cvv_present": cvv, "vault": vault,
	}
}

func (s *Server) paymentSettingsPut(w http.ResponseWriter, r *http.Request) {
	sqldb := s.Registry.DB()
	if sqldb == nil || !sqldb.Writable() {
		http.Error(w, "database not writable", http.StatusServiceUnavailable)
		return
	}
	var body struct {
		Action         string          `json:"action"`
		ID             string          `json:"id"`
		Label          string          `json:"label"`
		HolderName     string          `json:"holder_name"`
		Email          string          `json:"email"`
		Phone          string          `json:"phone"`
		BillingAddress json.RawMessage `json:"billing_address"`
		CardExpiry     string          `json:"card_expiry"`
		PAN            string          `json:"pan"`
		CVV            string          `json:"cvv"`
		Allowlist      []string        `json:"allowlist"`
		Profile        *struct {
			ID             string          `json:"id"`
			Label          string          `json:"label"`
			HolderName     string          `json:"holder_name"`
			Email          string          `json:"email"`
			Phone          string          `json:"phone"`
			BillingAddress json.RawMessage `json:"billing_address"`
			CardExpiry     string          `json:"card_expiry"`
			PAN            string          `json:"pan"`
			CVV            string          `json:"cvv"`
		} `json:"profile"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&body); err != nil {
		http.Error(w, "bad json", http.StatusBadRequest)
		return
	}
	if body.Profile != nil {
		if body.ID == "" {
			body.ID = body.Profile.ID
		}
		if body.Label == "" {
			body.Label = body.Profile.Label
		}
		if body.HolderName == "" {
			body.HolderName = body.Profile.HolderName
		}
		if body.Email == "" {
			body.Email = body.Profile.Email
		}
		if body.Phone == "" {
			body.Phone = body.Profile.Phone
		}
		if len(body.BillingAddress) == 0 {
			body.BillingAddress = body.Profile.BillingAddress
		}
		if body.CardExpiry == "" {
			body.CardExpiry = body.Profile.CardExpiry
		}
		if body.PAN == "" {
			body.PAN = body.Profile.PAN
		}
		if body.CVV == "" {
			body.CVV = body.Profile.CVV
		}
	}
	action := strings.ToLower(strings.TrimSpace(body.Action))
	if action == "" {
		if body.Allowlist != nil && body.ID == "" {
			action = "set_allowlist"
		} else if body.ID != "" {
			action = "upsert"
		}
	}
	mgr := s.browserManager()
	u := auth.UserFromContext(r.Context())

	switch action {
	case "reset_allowlist":
		if err := sqldb.ClearPaymentAllowlist(); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		auth.LogAction("settings_payment_allowlist_reset", "", u)
	case "set_allowlist":
		if err := sqldb.SetPaymentAllowlist(body.Allowlist); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		auth.LogAction("settings_payment_allowlist", "n="+itoa(len(body.Allowlist)), u)
	case "delete":
		id := strings.TrimSpace(body.ID)
		if err := sqldb.DeletePaymentProfile(id); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if mgr != nil {
			_ = mgr.DeletePaymentSecrets(id)
		}
		auth.LogAction("settings_payment_delete", "id="+id, u)
	case "upsert", "create", "update":
		id := strings.TrimSpace(body.ID)
		if !db.ValidPaymentSlug(id) {
			body.PAN, body.CVV = "", ""
			http.Error(w, "id must be a slug", http.StatusBadRequest)
			return
		}
		existing, getErr := sqldb.GetPaymentProfile(id)
		row := db.PaymentProfile{
			ID: id, Label: body.Label, HolderName: body.HolderName, Email: body.Email, Phone: body.Phone,
			BillingAddress: body.BillingAddress, CardExpiry: body.CardExpiry,
		}
		if getErr == nil {
			if row.Label == "" {
				row.Label = existing.Label
			}
			row.CardBrand = existing.CardBrand
			row.CardLast4 = existing.CardLast4
			if row.CardExpiry == "" {
				row.CardExpiry = existing.CardExpiry
			}
		}
		if body.PAN != "" {
			if mgr == nil {
				body.PAN, body.CVV = "", ""
				http.Error(w, "browser manager required to vault PAN", http.StatusServiceUnavailable)
				return
			}
			norm := browser.NormalizePAN(body.PAN)
			body.PAN = ""
			if norm == "" {
				body.CVV = ""
				http.Error(w, "pan must be 12–19 digits", http.StatusBadRequest)
				return
			}
			if err := mgr.StorePaymentSecret(id, "pan", norm); err != nil {
				body.CVV = ""
				http.Error(w, "vault write failed", http.StatusInternalServerError)
				return
			}
			row.CardBrand = browser.CardBrand(norm)
			row.CardLast4 = browser.CardLast4(norm)
			norm = ""
		}
		if body.CVV != "" {
			if mgr == nil {
				body.CVV = ""
				http.Error(w, "browser manager required to vault CVV", http.StatusServiceUnavailable)
				return
			}
			if err := mgr.StorePaymentSecret(id, "cvv", strings.TrimSpace(body.CVV)); err != nil {
				body.CVV = ""
				http.Error(w, "vault write failed", http.StatusInternalServerError)
				return
			}
			body.CVV = ""
		}
		if err := sqldb.UpsertPaymentProfile(row); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		auth.LogAction("settings_payment_upsert", "id="+id, u)
	default:
		body.PAN, body.CVV = "", ""
		http.Error(w, "action must be upsert|delete|set_allowlist|reset_allowlist", http.StatusBadRequest)
		return
	}
	body.PAN, body.CVV = "", ""
	s.paymentSettingsGet(w, r)
}
