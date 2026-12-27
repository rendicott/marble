package browser

import (
	"regexp"
	"strings"
)

var (
	cookieHeaderRE = regexp.MustCompile(`(?i)((?:set-)?cookie)\s*[:=]\s*[^\r\n]+`)
	cookieJSONRE   = regexp.MustCompile(`(?i)"(?:cookies|cookie)"\s*:\s*(\[[^\]]*\]|"[^"]*"|\{[^}]*\})`)
	getCookiesRE   = regexp.MustCompile(`(?i)Network\.getCookies`)
	docCookieRE    = regexp.MustCompile(`(?i)document\.cookie\s*=\s*[^;\n]+|document\.cookie`)
	storageDumpRE  = regexp.MustCompile(`(?i)(localStorage|sessionStorage)(\s*[:=]\s*|\s+)(\{[\s\S]*?\}|\[[\s\S]*?\]|"[^"]{8,}")`)
	storageCallRE  = regexp.MustCompile(`(?i)(localStorage|sessionStorage)\.(getItem|key|length)[^;\n]*`)
)

// ScrubResult redacts cookies, document.cookie, Network.getCookies, and
// localStorage/sessionStorage dumps from tool-facing text.
func ScrubResult(s string) string {
	if s == "" {
		return s
	}
	out := s
	out = cookieHeaderRE.ReplaceAllString(out, `${1}: [redacted:cookie]`)
	out = cookieJSONRE.ReplaceAllString(out, `"cookies":[redacted:cookie]`)
	out = getCookiesRE.ReplaceAllString(out, `[redacted:cookie]`)
	out = docCookieRE.ReplaceAllString(out, `[redacted:cookie]`)
	out = storageDumpRE.ReplaceAllString(out, `${1} [redacted:storage]`)
	out = storageCallRE.ReplaceAllString(out, `[redacted:storage]`)
	return out
}

// EvalLeaksSecrets reports whether an eval expression would dump cookies or storage.
func EvalLeaksSecrets(expr string) bool {
	low := strings.ToLower(expr)
	needles := []string{
		"document.cookie",
		"localstorage",
		"sessionstorage",
		"network.getcookies",
		"network.getallcookies",
		"getcookies",
	}
	for _, n := range needles {
		if strings.Contains(low, n) {
			return true
		}
	}
	return false
}
