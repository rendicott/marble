package browser

import (
	"fmt"
	"net/url"
	"strings"
)

func checkLoopbackBind(bind string) error {
	b := strings.ToLower(strings.TrimSpace(bind))
	switch b {
	case "127.0.0.1", "::1", "localhost":
		return nil
	default:
		return fmt.Errorf("browser: cdp_bind must be loopback (127.0.0.1 or ::1), got %q", bind)
	}
}

func checkLoopbackEndpoint(endpoint string) error {
	raw := strings.TrimSpace(endpoint)
	parse := raw
	if parse != "" && !strings.Contains(parse, "://") {
		parse = "http://" + parse
	}
	u, err := url.Parse(parse)
	if err != nil {
		return fmt.Errorf("browser: attach_endpoint: %w", err)
	}
	host := u.Hostname()
	if host == "" {
		// host:port form
		host = raw
		if h, _, err := splitHostPortLoose(raw); err == nil {
			host = h
		}
	}
	switch strings.ToLower(host) {
	case "127.0.0.1", "::1", "localhost":
		return nil
	default:
		return fmt.Errorf("browser: attach_endpoint must be loopback, got %q", endpoint)
	}
}

func splitHostPortLoose(s string) (string, string, error) {
	s = strings.TrimPrefix(s, "http://")
	s = strings.TrimPrefix(s, "https://")
	s = strings.TrimPrefix(s, "ws://")
	if i := strings.LastIndex(s, ":"); i > 0 {
		return s[:i], s[i+1:], nil
	}
	return s, "", fmt.Errorf("no port")
}

// NormalizeURL ensures http(s) and returns the parsed URL.
func NormalizeURL(raw string) (*url.URL, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, fmt.Errorf("url is required")
	}
	if !strings.Contains(raw, "://") {
		raw = "https://" + raw
	}
	u, err := url.Parse(raw)
	if err != nil {
		return nil, err
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return nil, fmt.Errorf("only http(s) URLs are allowed, got %s", u.Scheme)
	}
	if u.Host == "" {
		return nil, fmt.Errorf("url missing host")
	}
	return u, nil
}

// CheckAllowedOrigin rejects a URL when allowed_origins is non-empty and the
// scheme+host is not listed. Empty allowlist permits any http(s) URL.
func CheckAllowedOrigin(raw string, allowed []string) error {
	u, err := NormalizeURL(raw)
	if err != nil {
		return err
	}
	if len(allowed) == 0 {
		return nil
	}
	wantHost := strings.ToLower(u.Hostname())
	wantScheme := strings.ToLower(u.Scheme)
	for _, a := range allowed {
		a = strings.TrimSpace(a)
		if a == "" {
			continue
		}
		if !strings.Contains(a, "://") {
			if strings.EqualFold(a, wantHost) || strings.EqualFold(a, u.Host) {
				return nil
			}
			continue
		}
		au, err := url.Parse(a)
		if err != nil {
			continue
		}
		if strings.EqualFold(au.Scheme, wantScheme) && strings.EqualFold(au.Hostname(), wantHost) {
			return nil
		}
	}
	return fmt.Errorf("origin %s://%s is not in allowed_origins", wantScheme, u.Host)
}

// publicSuffixes is a compact eTLD set used to refuse vault writes whose
// origin is only a public suffix (ADR-0044 P3.4: "com", "co.uk").
var publicSuffixes = map[string]struct{}{
	"com": {}, "net": {}, "org": {}, "edu": {}, "gov": {}, "mil": {}, "int": {},
	"io": {}, "co": {}, "ai": {}, "app": {}, "dev": {}, "info": {}, "biz": {},
	"uk": {}, "au": {}, "nz": {}, "jp": {}, "kr": {}, "cn": {}, "in": {}, "br": {},
	"de": {}, "fr": {}, "it": {}, "es": {}, "nl": {}, "se": {}, "no": {}, "fi": {},
	"ca": {}, "us": {}, "ru": {}, "ch": {}, "at": {}, "be": {}, "pl": {}, "cz": {},
	"co.uk": {}, "org.uk": {}, "ac.uk": {}, "gov.uk": {},
	"com.au": {}, "net.au": {}, "org.au": {},
	"co.nz": {}, "co.jp": {}, "com.br": {}, "co.in": {}, "com.cn": {},
	"co.za": {}, "com.mx": {}, "com.ar": {},
}

// IsPublicSuffixOrigin reports whether origin is only a public suffix
// (no registrable label), e.g. "com", "https://co.uk".
func IsPublicSuffixOrigin(origin string) bool {
	host := originHost(origin)
	host = strings.TrimSuffix(host, ".")
	if host == "" {
		return true
	}
	if _, ok := publicSuffixes[host]; ok {
		return true
	}
	if !strings.Contains(host, ".") {
		return true
	}
	return false
}
