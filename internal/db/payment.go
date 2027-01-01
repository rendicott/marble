package db

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
)

const SettingPaymentAllowlist = "payment_processor_allowlist"

var paymentSlugRE = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,62}$`)

// PaymentProfile is metadata only. PAN/CVV are never columns.
type PaymentProfile struct {
	ID             string          `json:"id"`
	Label          string          `json:"label"`
	HolderName     string          `json:"holder_name"`
	Email          string          `json:"email"`
	Phone          string          `json:"phone"`
	BillingAddress json.RawMessage `json:"billing_address"`
	CardBrand      string          `json:"card_brand"`
	CardLast4      string          `json:"card_last4"`
	CardExpiry     string          `json:"card_expiry"`
	CreatedAt      string          `json:"created_at"`
	UpdatedAt      string          `json:"updated_at"`
	PANPresent     bool            `json:"pan_present"`
	CVVPresent     bool            `json:"cvv_present"`
}

func (d *DB) migrateV17toV18() error {
	if d.SQL == nil {
		return fmt.Errorf("no database")
	}
	tx, err := d.SQL.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	stmts := []string{
		`CREATE TABLE IF NOT EXISTS payment_profiles (
			id TEXT PRIMARY KEY,
			label TEXT NOT NULL DEFAULT '',
			holder_name TEXT NOT NULL DEFAULT '',
			email TEXT NOT NULL DEFAULT '',
			phone TEXT NOT NULL DEFAULT '',
			billing_address TEXT NOT NULL DEFAULT '{}',
			card_brand TEXT NOT NULL DEFAULT '',
			card_last4 TEXT NOT NULL DEFAULT '',
			card_expiry TEXT NOT NULL DEFAULT '',
			created_at TEXT NOT NULL,
			updated_at TEXT NOT NULL
		)`,
	}
	for _, s := range stmts {
		if _, err := tx.Exec(s); err != nil {
			return fmt.Errorf("migrate v18: %w", err)
		}
	}
	if _, err := tx.Exec(`UPDATE schema_meta SET schema_version = 18, updated_at = ? WHERE id = 1`, UTCNow()); err != nil {
		return fmt.Errorf("migrate v18: %w", err)
	}
	return tx.Commit()
}

// ValidPaymentSlug reports whether id is a payment profile slug.
func ValidPaymentSlug(id string) bool {
	return paymentSlugRE.MatchString(strings.TrimSpace(id))
}

func normalizeBillingJSON(raw json.RawMessage) string {
	s := strings.TrimSpace(string(raw))
	if s == "" || s == "null" {
		return "{}"
	}
	var v interface{}
	if err := json.Unmarshal([]byte(s), &v); err != nil {
		return "{}"
	}
	b, err := json.Marshal(v)
	if err != nil {
		return "{}"
	}
	return string(b)
}

func scanPaymentProfile(scanner interface {
	Scan(dest ...any) error
}) (PaymentProfile, error) {
	var p PaymentProfile
	var addr string
	err := scanner.Scan(&p.ID, &p.Label, &p.HolderName, &p.Email, &p.Phone, &addr,
		&p.CardBrand, &p.CardLast4, &p.CardExpiry, &p.CreatedAt, &p.UpdatedAt)
	if err != nil {
		return p, err
	}
	if strings.TrimSpace(addr) == "" {
		addr = "{}"
	}
	p.BillingAddress = json.RawMessage(addr)
	return p, nil
}

const paymentProfileCols = `id, label, holder_name, email, phone, billing_address, card_brand, card_last4, card_expiry, created_at, updated_at`

// ListPaymentProfiles returns metadata rows ordered by id.
func (d *DB) ListPaymentProfiles() ([]PaymentProfile, error) {
	if d == nil || !d.Writable() {
		return []PaymentProfile{}, nil
	}
	rows, err := d.SQL.Query(`SELECT ` + paymentProfileCols + ` FROM payment_profiles ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []PaymentProfile{}
	for rows.Next() {
		p, err := scanPaymentProfile(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// GetPaymentProfile returns one metadata row.
func (d *DB) GetPaymentProfile(id string) (PaymentProfile, error) {
	var zero PaymentProfile
	if d == nil || !d.Writable() {
		return zero, fmt.Errorf("database not writable")
	}
	id = strings.TrimSpace(id)
	row := d.SQL.QueryRow(`SELECT `+paymentProfileCols+` FROM payment_profiles WHERE id=?`, id)
	p, err := scanPaymentProfile(row)
	if err == sql.ErrNoRows {
		return zero, fmt.Errorf("payment profile %q not found", id)
	}
	return p, err
}

// UpsertPaymentProfile inserts or updates metadata. PAN/CVV are not accepted here.
func (d *DB) UpsertPaymentProfile(p PaymentProfile) error {
	if d == nil || !d.Writable() {
		return fmt.Errorf("database not writable")
	}
	p.ID = strings.TrimSpace(p.ID)
	if !ValidPaymentSlug(p.ID) {
		return fmt.Errorf("id must be a slug: lowercase letter, then letters/digits/_/-")
	}
	now := UTCNow()
	addr := normalizeBillingJSON(p.BillingAddress)
	var exists int
	_ = d.SQL.QueryRow(`SELECT COUNT(*) FROM payment_profiles WHERE id=?`, p.ID).Scan(&exists)
	if exists == 0 {
		_, err := d.SQL.Exec(`INSERT INTO payment_profiles
			(id, label, holder_name, email, phone, billing_address, card_brand, card_last4, card_expiry, created_at, updated_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			p.ID, strings.TrimSpace(p.Label), strings.TrimSpace(p.HolderName), strings.TrimSpace(p.Email),
			strings.TrimSpace(p.Phone), addr, strings.TrimSpace(p.CardBrand), strings.TrimSpace(p.CardLast4),
			strings.TrimSpace(p.CardExpiry), now, now)
		return err
	}
	_, err := d.SQL.Exec(`UPDATE payment_profiles SET
		label=?, holder_name=?, email=?, phone=?, billing_address=?, card_brand=?, card_last4=?, card_expiry=?, updated_at=?
		WHERE id=?`,
		strings.TrimSpace(p.Label), strings.TrimSpace(p.HolderName), strings.TrimSpace(p.Email),
		strings.TrimSpace(p.Phone), addr, strings.TrimSpace(p.CardBrand), strings.TrimSpace(p.CardLast4),
		strings.TrimSpace(p.CardExpiry), now, p.ID)
	return err
}

// DeletePaymentProfile removes the metadata row.
func (d *DB) DeletePaymentProfile(id string) error {
	if d == nil || !d.Writable() {
		return fmt.Errorf("database not writable")
	}
	id = strings.TrimSpace(id)
	res, err := d.SQL.Exec(`DELETE FROM payment_profiles WHERE id=?`, id)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return fmt.Errorf("payment profile %q not found", id)
	}
	return nil
}

// PaymentAllowlistJSON returns the stored allowlist JSON array, or "" if unset.
func (d *DB) PaymentAllowlistJSON() string {
	if d == nil || !d.Writable() {
		return ""
	}
	return d.SettingString(SettingPaymentAllowlist, "")
}

// SetPaymentAllowlist stores a JSON array of hosts.
func (d *DB) SetPaymentAllowlist(hosts []string) error {
	if d == nil || !d.Writable() {
		return fmt.Errorf("database not writable")
	}
	clean := make([]string, 0, len(hosts))
	seen := map[string]bool{}
	for _, h := range hosts {
		h = strings.ToLower(strings.TrimSpace(h))
		h = strings.TrimPrefix(h, "*.")
		if h == "" || seen[h] {
			continue
		}
		seen[h] = true
		clean = append(clean, h)
	}
	b, err := json.Marshal(clean)
	if err != nil {
		return err
	}
	_, err = d.SQL.Exec(`
		INSERT INTO settings (key, value, updated_at) VALUES (?, ?, ?)
		ON CONFLICT(key) DO UPDATE SET value=excluded.value, updated_at=excluded.updated_at
	`, SettingPaymentAllowlist, string(b), UTCNow())
	return err
}

// ClearPaymentAllowlist removes a custom allowlist so defaults apply.
func (d *DB) ClearPaymentAllowlist() error {
	if d == nil || !d.Writable() {
		return fmt.Errorf("database not writable")
	}
	_, err := d.SQL.Exec(`DELETE FROM settings WHERE key=?`, SettingPaymentAllowlist)
	return err
}
