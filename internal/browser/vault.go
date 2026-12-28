package browser

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/sha1"
	"database/sql"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/godbus/dbus/v5"
	"golang.org/x/crypto/pbkdf2"
	_ "modernc.org/sqlite"
)

const (
	osCryptSalt       = "saltysalt"
	osCryptIterations = 1
	osCryptKeyLen     = 16
	osCryptIV         = "                " // 16 spaces
	legacyPeanuts     = "peanuts"
	loginDataName     = "Login Data"
)

// VaultEntry is a password-free view of one Login Data row.
type VaultEntry struct {
	Origin    string `json:"origin"`
	Username  string `json:"username"`
	ChangedAt string `json:"changed_at,omitempty"`
	CreatedAt string `json:"created_at,omitempty"`
}

type vaultSecret struct {
	VaultEntry
	password string
}

type oscryptKey struct {
	password    string
	fromKeyring bool
}

func (m *Manager) oscryptPassword() oscryptKey {
	if m != nil && m.SafeStorage != nil {
		pw, keyed, err := m.SafeStorage()
		if err == nil && strings.TrimSpace(pw) != "" {
			return oscryptKey{password: pw, fromKeyring: keyed}
		}
	}
	if pw, ok := chromeSafeStoragePassword(); ok && strings.TrimSpace(pw) != "" {
		return oscryptKey{password: pw, fromKeyring: true}
	}
	return oscryptKey{password: legacyPeanuts, fromKeyring: false}
}

func deriveOSCryptKey(password string) []byte {
	return pbkdf2.Key([]byte(password), []byte(osCryptSalt), osCryptIterations, osCryptKeyLen, sha1.New)
}

func encryptLoginPassword(plain, password string) ([]byte, error) {
	block, err := aes.NewCipher(deriveOSCryptKey(password))
	if err != nil {
		return nil, err
	}
	padded := pkcs7Pad([]byte(plain), aes.BlockSize)
	out := make([]byte, len(padded))
	cipher.NewCBCEncrypter(block, []byte(osCryptIV)).CryptBlocks(out, padded)
	return append([]byte("v10"), out...), nil
}

func decryptLoginPassword(blob []byte, password string) (string, error) {
	if len(blob) == 0 {
		return "", fmt.Errorf("empty ciphertext")
	}
	raw := blob
	if len(blob) >= 3 && (string(blob[:3]) == "v10" || string(blob[:3]) == "v11") {
		raw = blob[3:]
	}
	if len(raw) == 0 || len(raw)%aes.BlockSize != 0 {
		return "", fmt.Errorf("ciphertext length")
	}
	block, err := aes.NewCipher(deriveOSCryptKey(password))
	if err != nil {
		return "", err
	}
	plain := make([]byte, len(raw))
	cipher.NewCBCDecrypter(block, []byte(osCryptIV)).CryptBlocks(plain, raw)
	unpadded, err := pkcs7Unpad(plain, aes.BlockSize)
	if err != nil {
		return "", err
	}
	return string(unpadded), nil
}

func pkcs7Pad(b []byte, size int) []byte {
	n := size - (len(b) % size)
	out := make([]byte, len(b)+n)
	copy(out, b)
	for i := len(b); i < len(out); i++ {
		out[i] = byte(n)
	}
	return out
}

func pkcs7Unpad(b []byte, size int) ([]byte, error) {
	if len(b) == 0 || len(b)%size != 0 {
		return nil, fmt.Errorf("bad padding")
	}
	n := int(b[len(b)-1])
	if n == 0 || n > size || n > len(b) {
		return nil, fmt.Errorf("bad padding")
	}
	for i := 0; i < n; i++ {
		if b[len(b)-1-i] != byte(n) {
			return nil, fmt.Errorf("bad padding")
		}
	}
	return b[:len(b)-n], nil
}

func chromeSafeStoragePassword() (string, bool) {
	conn, err := dbus.ConnectSessionBus()
	if err != nil {
		return "", false
	}
	defer conn.Close()

	svc := conn.Object("org.freedesktop.secrets", "/org/freedesktop/secrets")
	var unlocked, locked []dbus.ObjectPath
	var session dbus.ObjectPath
	var unused dbus.Variant
	if err := svc.Call("org.freedesktop.Secret.Service.OpenSession", 0, "plain", dbus.MakeVariant("")).Store(&unused, &session); err != nil {
		return "", false
	}
	for _, app := range []string{"chrome", "chromium", "google-chrome"} {
		unlocked, locked = nil, nil
		attrs := map[string]string{"application": app}
		if err := svc.Call("org.freedesktop.Secret.Service.SearchItems", 0, attrs).Store(&unlocked, &locked); err != nil {
			continue
		}
		paths := append([]dbus.ObjectPath{}, unlocked...)
		if len(locked) > 0 {
			var prompt dbus.ObjectPath
			_ = svc.Call("org.freedesktop.Secret.Service.Unlock", 0, locked).Store(&unlocked, &prompt)
			paths = append(paths, locked...)
		}
		for _, p := range paths {
			if pw, ok := readSecretItem(conn, p, session); ok {
				return pw, true
			}
		}
	}
	return "", false
}

func readSecretItem(conn *dbus.Conn, path, session dbus.ObjectPath) (string, bool) {
	item := conn.Object("org.freedesktop.secrets", path)
	label, _ := item.GetProperty("org.freedesktop.Secret.Item.Label")
	labelStr, _ := label.Value().(string)
	if labelStr != "" && !strings.Contains(strings.ToLower(labelStr), "safe storage") &&
		!strings.Contains(strings.ToLower(labelStr), "chrome") &&
		!strings.Contains(strings.ToLower(labelStr), "chromium") {
		// Still try: some items are unlabeled besides application=.
	}
	var secret struct {
		Session     dbus.ObjectPath
		Parameters  []byte
		Value       []byte
		ContentType string
	}
	if err := item.Call("org.freedesktop.Secret.Item.GetSecret", 0, session).Store(&secret); err != nil {
		return "", false
	}
	pw := strings.TrimSpace(string(secret.Value))
	if pw == "" {
		return "", false
	}
	return pw, true
}

func loginDataPath(userDataDir, profileDirectory string) string {
	dir := profileDirectoryPath(userDataDir, profileDirectory)
	if dir == "" {
		return ""
	}
	return filepath.Join(dir, loginDataName)
}

func copyLoginDataTemp(src string) (string, func(), error) {
	if src == "" {
		return "", nil, fmt.Errorf("login data path empty")
	}
	if _, err := os.Stat(src); err != nil {
		return "", nil, err
	}
	tmpDir, err := os.MkdirTemp("", "marble-login-")
	if err != nil {
		return "", nil, err
	}
	cleanup := func() { _ = os.RemoveAll(tmpDir) }
	dst := filepath.Join(tmpDir, loginDataName)
	if err := copyFile(src, dst); err != nil {
		cleanup()
		return "", nil, err
	}
	for _, suf := range []string{"-wal", "-shm", "-journal"} {
		if _, err := os.Stat(src + suf); err == nil {
			_ = copyFile(src+suf, dst+suf)
		}
	}
	return dst, cleanup, nil
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	defer out.Close()
	_, err = io.Copy(out, in)
	return err
}

const loginDataSchema = `
CREATE TABLE IF NOT EXISTS logins (
  origin_url VARCHAR NOT NULL,
  action_url VARCHAR,
  username_element VARCHAR,
  username_value VARCHAR,
  password_element VARCHAR,
  password_value BLOB,
  submit_element VARCHAR,
  signon_realm VARCHAR NOT NULL,
  date_created INTEGER NOT NULL,
  blacklisted_by_user INTEGER NOT NULL,
  scheme INTEGER NOT NULL,
  password_type INTEGER,
  times_used INTEGER,
  form_data BLOB,
  display_name VARCHAR,
  icon_url VARCHAR,
  federation_url VARCHAR,
  skip_zero_click INTEGER,
  generation_upload_status INTEGER,
  possible_username_pairs BLOB,
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  date_last_used INTEGER NOT NULL DEFAULT 0,
  moving_blocked_for BLOB,
  date_password_modified INTEGER NOT NULL DEFAULT 0
);
`

func openLoginDB(path string, create bool) (*sql.DB, error) {
	if path == "" {
		return nil, fmt.Errorf("login data path empty")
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
		if _, err := db.Exec(loginDataSchema); err != nil {
			_ = db.Close()
			return nil, err
		}
	}
	return db, nil
}

func chromeEpochMicros(t time.Time) int64 {
	// Chrome stores microseconds since 1601-01-01 UTC.
	return t.UTC().UnixMicro() + 11644473600000000
}

func chromeMicrosTime(n int64) string {
	if n <= 0 {
		return ""
	}
	unix := n - 11644473600000000
	if unix < 0 {
		return ""
	}
	return time.UnixMicro(unix).UTC().Format(time.RFC3339)
}

func normalizeVaultOrigin(origin string) (string, error) {
	origin = strings.TrimSpace(origin)
	if origin == "" {
		return "", fmt.Errorf("origin required")
	}
	if !strings.Contains(origin, "://") {
		origin = "https://" + origin
	}
	u, err := NormalizeURL(origin)
	if err != nil {
		return "", err
	}
	return u.Scheme + "://" + u.Host, nil
}

func originHost(origin string) string {
	o, err := normalizeVaultOrigin(origin)
	if err != nil {
		return strings.ToLower(strings.TrimSpace(origin))
	}
	u, err := NormalizeURL(o)
	if err != nil {
		return ""
	}
	return strings.ToLower(u.Hostname())
}

func listVaultEntries(dbPath string) ([]VaultEntry, error) {
	db, err := openLoginDB(dbPath, false)
	if err != nil {
		if os.IsNotExist(err) {
			return []VaultEntry{}, nil
		}
		return nil, err
	}
	defer db.Close()
	rows, err := db.Query(`SELECT origin_url, username_value, date_created, date_password_modified FROM logins WHERE blacklisted_by_user=0`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []VaultEntry{}
	for rows.Next() {
		var origin, user string
		var created, modified int64
		if err := rows.Scan(&origin, &user, &created, &modified); err != nil {
			return nil, err
		}
		changed := modified
		if changed == 0 {
			changed = created
		}
		out = append(out, VaultEntry{
			Origin:    origin,
			Username:  user,
			CreatedAt: chromeMicrosTime(created),
			ChangedAt: chromeMicrosTime(changed),
		})
	}
	return out, rows.Err()
}

func lookupVaultSecret(dbPath, password, origin, username string) (vaultSecret, error) {
	var zero vaultSecret
	want, err := normalizeVaultOrigin(origin)
	if err != nil {
		return zero, err
	}
	db, err := openLoginDB(dbPath, false)
	if err != nil {
		return zero, fmt.Errorf("no vault entry for %s", want)
	}
	defer db.Close()
	q := `SELECT origin_url, username_value, password_value, date_created, date_password_modified FROM logins WHERE blacklisted_by_user=0`
	rows, err := db.Query(q)
	if err != nil {
		return zero, err
	}
	defer rows.Close()
	username = strings.TrimSpace(username)
	var found vaultSecret
	var hits int
	for rows.Next() {
		var originURL, user string
		var blob []byte
		var created, modified int64
		if err := rows.Scan(&originURL, &user, &blob, &created, &modified); err != nil {
			return zero, err
		}
		got, err := normalizeVaultOrigin(originURL)
		if err != nil {
			got = originURL
		}
		if !strings.EqualFold(got, want) && !strings.EqualFold(originHost(originURL), originHost(want)) {
			continue
		}
		if username != "" && user != username {
			continue
		}
		plain, err := decryptLoginPassword(blob, password)
		if err != nil {
			continue
		}
		changed := modified
		if changed == 0 {
			changed = created
		}
		found = vaultSecret{
			VaultEntry: VaultEntry{
				Origin:    originURL,
				Username:  user,
				CreatedAt: chromeMicrosTime(created),
				ChangedAt: chromeMicrosTime(changed),
			},
			password: plain,
		}
		hits++
		if username != "" {
			break
		}
	}
	if hits == 0 {
		return zero, fmt.Errorf("no vault entry for %s", want)
	}
	if hits > 1 && username == "" {
		return zero, fmt.Errorf("ambiguous vault entries for %s — pass username", want)
	}
	return found, nil
}

func upsertVaultLogin(dbPath, keyPassword, origin, username, secret string) error {
	originURL, err := normalizeVaultOrigin(origin)
	if err != nil {
		return err
	}
	blob, err := encryptLoginPassword(secret, keyPassword)
	if err != nil {
		return err
	}
	db, err := openLoginDB(dbPath, true)
	if err != nil {
		return err
	}
	defer db.Close()
	now := chromeEpochMicros(time.Now())
	realm := originURL + "/"
	id, err := findLoginID(db, originURL, username)
	if err != nil {
		return err
	}
	if id > 0 {
		_, err = db.Exec(`UPDATE logins SET password_value=?, date_password_modified=?, signon_realm=? WHERE id=?`, blob, now, realm, id)
		return err
	}
	_, err = db.Exec(`INSERT INTO logins (
		origin_url, action_url, username_element, username_value, password_element, password_value,
		submit_element, signon_realm, date_created, blacklisted_by_user, scheme, password_type,
		times_used, form_data, display_name, icon_url, federation_url, skip_zero_click,
		generation_upload_status, date_last_used, date_password_modified
	) VALUES (?, ?, '', ?, '', ?, '', ?, ?, 0, 1, 0, 0, X'', '', '', '', 0, 0, 0, ?)`, // scheme=1 PASSWORD_FORM (origin_url semantics; syncable)
		originURL, originURL+"/", username, blob, realm, now, now)
	return err
}

func findLoginID(db *sql.DB, originURL, username string) (int64, error) {
	var id int64
	err := db.QueryRow(`SELECT id FROM logins WHERE origin_url=? AND username_value=? AND blacklisted_by_user=0`, originURL, username).Scan(&id)
	if err == nil {
		return id, nil
	}
	if err != sql.ErrNoRows {
		return 0, err
	}
	rows, err := db.Query(`SELECT id, origin_url, username_value FROM logins WHERE blacklisted_by_user=0`)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	for rows.Next() {
		var rid int64
		var o, u string
		if rows.Scan(&rid, &o, &u) != nil {
			continue
		}
		if u == username && strings.EqualFold(originHost(o), originHost(originURL)) {
			return rid, nil
		}
	}
	return 0, rows.Err()
}
