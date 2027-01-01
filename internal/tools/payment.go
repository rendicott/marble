package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/rendicott/marble/internal/browser"
	"github.com/rendicott/marble/internal/db"
)

func (r *Registry) paymentDB() (*db.DB, error) {
	if r == nil || r.PaymentDB == nil || !r.PaymentDB.Writable() {
		return nil, fmt.Errorf("payment profiles unavailable (database not writable)")
	}
	return r.PaymentDB, nil
}

func (r *Registry) paymentAllowlist() []string {
	if r == nil || r.PaymentDB == nil {
		return browser.DefaultPaymentAllowlist()
	}
	return browser.ParsePaymentAllowlist(r.PaymentDB.PaymentAllowlistJSON())
}

func (r *Registry) decoratePaymentProfile(p db.PaymentProfile) db.PaymentProfile {
	if r != nil && r.Browser != nil {
		p.PANPresent = r.Browser.PaymentSecretPresent(p.ID, "pan")
		p.CVVPresent = r.Browser.PaymentSecretPresent(p.ID, "cvv")
	}
	return p
}

func paymentPublic(p db.PaymentProfile) map[string]interface{} {
	addr := json.RawMessage(p.BillingAddress)
	if len(addr) == 0 {
		addr = json.RawMessage(`{}`)
	}
	return map[string]interface{}{
		"id":              p.ID,
		"label":           p.Label,
		"holder_name":     p.HolderName,
		"email":           p.Email,
		"phone":           p.Phone,
		"billing_address": addr,
		"card_brand":      p.CardBrand,
		"card_last4":      p.CardLast4,
		"card_expiry":     p.CardExpiry,
		"created_at":      p.CreatedAt,
		"updated_at":      p.UpdatedAt,
		"pan_present":     p.PANPresent,
		"cvv_present":     p.CVVPresent,
		"vault":           vaultChip(p),
	}
}

func vaultChip(p db.PaymentProfile) string {
	if p.PANPresent {
		return "stored ✓ vault"
	}
	return ""
}

func (r *Registry) paymentProfiles(argsJSON string, tc *TurnContext) (string, error) {
	sqldb, err := r.paymentDB()
	if err != nil {
		return "", err
	}
	var args struct {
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
	}
	if err := parseArgs(argsJSON, &args); err != nil {
		return "", err
	}
	action := strings.ToLower(strings.TrimSpace(args.Action))
	switch action {
	case "list":
		rows, err := sqldb.ListPaymentProfiles()
		if err != nil {
			return "", err
		}
		out := make([]map[string]interface{}, 0, len(rows))
		for _, p := range rows {
			out = append(out, paymentPublic(r.decoratePaymentProfile(p)))
		}
		b, _ := json.MarshalIndent(map[string]interface{}{"profiles": out}, "", "  ")
		return scrubPaymentSecrets(string(b), args.PAN, args.CVV), nil
	case "get":
		if strings.TrimSpace(args.ID) == "" {
			return "", fmt.Errorf("id required")
		}
		p, err := sqldb.GetPaymentProfile(args.ID)
		if err != nil {
			return "", err
		}
		b, _ := json.MarshalIndent(paymentPublic(r.decoratePaymentProfile(p)), "", "  ")
		return scrubPaymentSecrets(string(b), args.PAN, args.CVV), nil
	case "create", "update":
		return r.paymentProfilesUpsert(sqldb, action, args.ID, args.Label, args.HolderName, args.Email, args.Phone, args.BillingAddress, args.CardExpiry, args.PAN, args.CVV)
	case "delete":
		if strings.TrimSpace(args.ID) == "" {
			return "", fmt.Errorf("id required")
		}
		if err := sqldb.DeletePaymentProfile(args.ID); err != nil {
			return "", err
		}
		if r.Browser != nil {
			_ = r.Browser.DeletePaymentSecrets(args.ID)
		}
		b, _ := json.Marshal(map[string]interface{}{"ok": true, "deleted": args.ID})
		return string(b), nil
	default:
		return "", fmt.Errorf("action must be list|get|create|update|delete")
	}
}

func (r *Registry) paymentProfilesUpsert(sqldb *db.DB, action, id, label, holder, email, phone string, addr json.RawMessage, expiry, pan, cvv string) (string, error) {
	id = strings.TrimSpace(id)
	if !db.ValidPaymentSlug(id) {
		pan, cvv = "", ""
		return "", fmt.Errorf("id must be a slug: lowercase letter, then letters/digits/_/-")
	}
	existing, getErr := sqldb.GetPaymentProfile(id)
	if action == "create" && getErr == nil {
		pan, cvv = "", ""
		return "", fmt.Errorf("payment profile %q already exists", id)
	}
	if action == "update" && getErr != nil {
		pan, cvv = "", ""
		return "", getErr
	}
	row := db.PaymentProfile{
		ID: id, Label: label, HolderName: holder, Email: email, Phone: phone,
		BillingAddress: addr, CardExpiry: expiry,
	}
	if action == "update" {
		if strings.TrimSpace(label) == "" {
			row.Label = existing.Label
		}
		if strings.TrimSpace(holder) == "" {
			row.HolderName = existing.HolderName
		}
		if strings.TrimSpace(email) == "" {
			row.Email = existing.Email
		}
		if strings.TrimSpace(phone) == "" {
			row.Phone = existing.Phone
		}
		if len(addr) == 0 {
			row.BillingAddress = existing.BillingAddress
		}
		if strings.TrimSpace(expiry) == "" {
			row.CardExpiry = existing.CardExpiry
		}
		row.CardBrand = existing.CardBrand
		row.CardLast4 = existing.CardLast4
	}
	if pan != "" {
		if r.Browser == nil {
			pan, cvv = "", ""
			return "", fmt.Errorf("browser manager required to vault PAN")
		}
		norm := browser.NormalizePAN(pan)
		if norm == "" {
			pan, cvv = "", ""
			return "", fmt.Errorf("pan must be 12–19 digits")
		}
		if err := r.Browser.StorePaymentSecret(id, "pan", norm); err != nil {
			pan, cvv = "", ""
			return "", err
		}
		row.CardBrand = browser.CardBrand(norm)
		row.CardLast4 = browser.CardLast4(norm)
		pan = ""
		norm = ""
	}
	if cvv != "" {
		if r.Browser == nil {
			cvv = ""
			return "", fmt.Errorf("browser manager required to vault CVV")
		}
		if err := r.Browser.StorePaymentSecret(id, "cvv", strings.TrimSpace(cvv)); err != nil {
			cvv = ""
			return "", err
		}
		cvv = ""
	}
	if err := sqldb.UpsertPaymentProfile(row); err != nil {
		return "", err
	}
	saved, err := sqldb.GetPaymentProfile(id)
	if err != nil {
		return "", err
	}
	b, _ := json.MarshalIndent(paymentPublic(r.decoratePaymentProfile(saved)), "", "  ")
	return string(b), nil
}

func scrubPaymentSecrets(text, pan, cvv string) string {
	if pan != "" {
		text = strings.ReplaceAll(text, pan, "[redacted:payment]")
		if n := browser.NormalizePAN(pan); n != "" {
			text = strings.ReplaceAll(text, n, "[redacted:payment]")
		}
	}
	if cvv != "" {
		text = strings.ReplaceAll(text, cvv, "[redacted:payment]")
	}
	return text
}

func (r *Registry) paymentFill(argsJSON string, tc *TurnContext) (string, error) {
	if err := r.browserReady(); err != nil {
		return "", err
	}
	sqldb, err := r.paymentDB()
	if err != nil {
		return "", err
	}
	var args struct {
		Profile string            `json:"profile"`
		Target  string            `json:"target"`
		Fields  map[string]string `json:"fields"`
		Tab     string            `json:"tab"`
	}
	if err := parseArgs(argsJSON, &args); err != nil {
		return "", err
	}
	id := strings.TrimSpace(args.Profile)
	if id == "" {
		return "", fmt.Errorf("profile required")
	}
	prof, err := sqldb.GetPaymentProfile(id)
	if err != nil {
		return "", err
	}
	contactOnly := contactOnlyFields(args.Fields)
	req := browser.PaymentFillRequest{
		ProfileID:   prof.ID,
		HolderName:  prof.HolderName,
		Email:       prof.Email,
		Phone:       prof.Phone,
		Address:     parseBillingMap(prof.BillingAddress),
		Expiry:      prof.CardExpiry,
		Brand:       prof.CardBrand,
		Last4:       prof.CardLast4,
		Target:      args.Target,
		Fields:      args.Fields,
		Allowlist:   r.paymentAllowlist(),
		ContactOnly: contactOnly,
	}
	if !contactOnly {
		if r.Browser.PaymentSecretPresent(id, "pan") {
			pan, err := r.Browser.LoadPaymentSecret(id, "pan")
			if err != nil {
				return "", err
			}
			req.PAN = pan
		}
		if r.Browser.PaymentSecretPresent(id, "cvv") {
			cvv, err := r.Browser.LoadPaymentSecret(id, "cvv")
			if err == nil {
				req.CVV = cvv
			}
		}
	}

	sid := ""
	if tc != nil {
		sid = tc.SessionID
	}
	browserProfile := r.sessionBrowserProfile(sid)
	ctx, cancel := r.browserCtx(tc)
	defer cancel()
	ctx = withOptionalTab(ctx, args.Tab)

	plan, err := r.Browser.PlanPaymentFill(ctx, browserProfile, req)
	req.PAN, req.CVV = "", ""
	if err != nil {
		plan.Wipe()
		return "", err
	}

	if plan.NeedsConfirm {
		accepted, confirmID, harnessURL, err := r.paymentFillConfirm(tc, plan)
		if err != nil {
			plan.Wipe()
			return "", err
		}
		if !accepted {
			plan.Wipe()
			out := map[string]interface{}{
				"accepted":   false,
				"ok":         false,
				"confirm_id": confirmID,
				"profile":    id,
				"risk":       "money",
				"hint":       "Denied or timed out. No keystrokes were sent.",
			}
			if harnessURL != "" {
				out["confirm_url"] = harnessURL
			}
			b, _ := json.Marshal(out)
			return string(b), nil
		}
	}

	res, err := r.Browser.ExecutePaymentFill(ctx, plan)
	plan.Wipe()
	if err != nil {
		return "", steerLocalBrowser(err)
	}
	b, _ := json.MarshalIndent(res, "", "  ")
	return string(b), nil
}

func contactOnlyFields(fields map[string]string) bool {
	if len(fields) == 0 {
		return false
	}
	for k := range fields {
		k = strings.ToLower(strings.TrimSpace(k))
		switch k {
		case "card_number", "pan", "cvv", "cvc", "cc-number", "cc-csc", "expiry", "cc-exp", "cc-exp-month", "cc-exp-year", "cc_name", "cc-name":
			return false
		}
	}
	return true
}

func parseBillingMap(raw json.RawMessage) map[string]string {
	out := map[string]string{}
	if len(raw) == 0 {
		return out
	}
	var m map[string]interface{}
	if json.Unmarshal(raw, &m) != nil {
		return out
	}
	for _, k := range []string{"line1", "line2", "city", "region", "postal", "country"} {
		if v, ok := m[k]; ok {
			out[k] = strings.TrimSpace(fmt.Sprint(v))
		}
	}
	return out
}

func (r *Registry) paymentFillConfirm(tc *TurnContext, plan browser.PaymentFillPlan) (bool, string, string, error) {
	sid := ""
	if tc != nil {
		sid = tc.SessionID
	}
	parent := context.Background()
	if tc != nil && tc.Ctx != nil {
		parent = tc.Ctx
	}
	timeout := r.credentialConfirmTimeout()
	if sid != "" {
		parent = browser.ContextWithSession(parent, sid)
	}
	ctx, cancel := context.WithTimeout(parent, timeout+30*time.Second)
	defer cancel()

	confirmID := uuid.NewString()
	expires := time.Now().Add(timeout)
	harnessURL := ""
	if r.PublicBaseURL != nil {
		if base := strings.TrimRight(strings.TrimSpace(r.PublicBaseURL()), "/"); base != "" {
			harnessURL = base + "/confirm/" + confirmID
		}
	}
	brand := plan.Brand
	if brand == "" {
		brand = "Card"
	}
	last4 := plan.Last4
	if last4 == "" {
		last4 = "????"
	}
	host := plan.TopHost
	if host == "" {
		host = browser.OriginHost(plan.TopOrigin)
	}
	n := plan.SecretFields
	if n == 0 {
		n = 1
	}
	prompt := fmt.Sprintf("Charge card •%s (%s) on %s — fill %d payment fields? Accept to proceed.", last4, brand, host, n)
	store := r.confirmStore()
	wait := store.Put(HarnessConfirm{
		ID:        confirmID,
		SessionID: sid,
		Prompt:    prompt,
		Risk:      "money",
		URL:       harnessURL,
		Source:    "payment_fill",
		CreatedAt: time.Now(),
		ExpiresAt: expires,
	})
	if tc != nil && tc.OnPeerConfirm != nil {
		tc.OnPeerConfirm(map[string]interface{}{
			"id":         confirmID,
			"session_id": sid,
			"prompt":     prompt,
			"risk":       "money",
			"url":        harnessURL,
			"expires_at": expires.UTC().Format(time.RFC3339),
			"source":     "payment_fill",
		})
	}
	accepted := false
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case accepted = <-wait:
	case <-timer.C:
		accepted = false
	case <-ctx.Done():
		accepted = false
	}
	return accepted, confirmID, harnessURL, nil
}
