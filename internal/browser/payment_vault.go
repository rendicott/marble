package browser

import (
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const paymentVaultName = "payment-vault.db"

func paymentVaultPath(memoryRoot string) string {
	if strings.TrimSpace(memoryRoot) == "" {
		return ""
	}
	return filepath.Join(memoryRoot, paymentVaultName)
}

func paymentSecretKey(id, kind string) string {
	return "payment:" + strings.TrimSpace(id) + ":" + kind
}

func openPaymentVault(path string, create bool) (*sql.DB, error) {
	if path == "" {
		return nil, fmt.Errorf("payment vault path empty")
	}
	if create {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			return nil, err
		}
	} else if _, err := os.Stat(path); err != nil {
		return nil, err
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(`PRAGMA busy_timeout=5000`); err != nil {
		_ = db.Close()
		return nil, err
	}
	if create {
		if _, err := db.Exec(`CREATE TABLE IF NOT EXISTS secrets (
			key TEXT PRIMARY KEY,
			ciphertext BLOB NOT NULL,
			updated_at TEXT NOT NULL
		)`); err != nil {
			_ = db.Close()
			return nil, err
		}
		_ = os.Chmod(path, 0o600)
	}
	return db, nil
}

func (m *Manager) paymentKey() oscryptKey {
	if m == nil {
		return oscryptKey{password: legacyPeanuts, fromKeyring: false}
	}
	return m.oscryptPassword()
}

// StorePaymentSecret encrypts PAN or CVV with the same oscrypt backend as browser_credentials.
func (m *Manager) StorePaymentSecret(id, kind, plain string) error {
	id = strings.TrimSpace(id)
	kind = strings.TrimSpace(kind)
	if id == "" || (kind != "pan" && kind != "cvv") {
		return fmt.Errorf("payment secret id and kind (pan|cvv) required")
	}
	if strings.TrimSpace(plain) == "" {
		return fmt.Errorf("empty secret")
	}
	path := paymentVaultPath(m.memoryRoot())
	db, err := openPaymentVault(path, true)
	if err != nil {
		return err
	}
	defer db.Close()
	key := m.paymentKey()
	blob, err := encryptLoginPassword(plain, key.password)
	if err != nil {
		return err
	}
	now := time.Now().UTC().Format(time.RFC3339)
	if m != nil && m.Now != nil {
		now = m.Now().UTC().Format(time.RFC3339)
	}
	_, err = db.Exec(`INSERT INTO secrets (key, ciphertext, updated_at) VALUES (?, ?, ?)
		ON CONFLICT(key) DO UPDATE SET ciphertext=excluded.ciphertext, updated_at=excluded.updated_at`,
		paymentSecretKey(id, kind), blob, now)
	return err
}

func (m *Manager) memoryRoot() string {
	if m == nil {
		return ""
	}
	return m.MemoryRoot
}

// LoadPaymentSecret decrypts a vaulted PAN or CVV. Caller must wipe the result.
func (m *Manager) LoadPaymentSecret(id, kind string) (string, error) {
	path := paymentVaultPath(m.memoryRoot())
	db, err := openPaymentVault(path, false)
	if err != nil {
		if os.IsNotExist(err) {
			return "", fmt.Errorf("no vaulted %s for profile %s", kind, id)
		}
		return "", err
	}
	defer db.Close()
	var blob []byte
	err = db.QueryRow(`SELECT ciphertext FROM secrets WHERE key=?`, paymentSecretKey(id, kind)).Scan(&blob)
	if err == sql.ErrNoRows {
		return "", fmt.Errorf("no vaulted %s for profile %s", kind, id)
	}
	if err != nil {
		return "", err
	}
	plain, err := decryptLoginPassword(blob, m.paymentKey().password)
	if err != nil {
		return "", fmt.Errorf("payment vault decrypt failed")
	}
	return plain, nil
}

// PaymentSecretPresent reports whether a vault key exists (no decrypt).
func (m *Manager) PaymentSecretPresent(id, kind string) bool {
	path := paymentVaultPath(m.memoryRoot())
	db, err := openPaymentVault(path, false)
	if err != nil {
		return false
	}
	defer db.Close()
	var n int
	_ = db.QueryRow(`SELECT COUNT(*) FROM secrets WHERE key=?`, paymentSecretKey(id, kind)).Scan(&n)
	return n > 0
}

// DeletePaymentSecrets removes PAN and CVV vault rows for a profile.
func (m *Manager) DeletePaymentSecrets(id string) error {
	path := paymentVaultPath(m.memoryRoot())
	db, err := openPaymentVault(path, false)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	defer db.Close()
	_, err = db.Exec(`DELETE FROM secrets WHERE key=? OR key=?`, paymentSecretKey(id, "pan"), paymentSecretKey(id, "cvv"))
	return err
}

// PaymentKeySource names the oscrypt key source (keyring|peanuts).
func (m *Manager) PaymentKeySource() string {
	return keySourceName(m.paymentKey())
}
