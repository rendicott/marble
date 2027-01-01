package browser

import (
	"encoding/json"
	"net/url"
	"strings"
)

// DefaultPaymentAllowlist is the processor host list for PAN/CVV fills (ADR-0045).
// Match is exact host or subdomain-of. Lookalikes such as js.stnipe.com fail.
func DefaultPaymentAllowlist() []string {
	return []string{
		"js.stripe.com",
		"checkout.stripe.com",
		"pay.google.com",
		"paypal.com",
		"www.paypal.com",
		"paypalobjects.com",
		"braintreegateway.com",
		"assets.braintreegateway.com",
		"secure.braintreegateway.com",
		"shift4.com",
		"adyen.com",
		"checkout.adyen.com",
		"authorize.net",
		"secure.authorize.net",
		"squareup.com",
		"worldpay.com",
		"checkout.com",
	}
}

// ParsePaymentAllowlist returns hosts from a JSON array, or defaults when empty/invalid.
func ParsePaymentAllowlist(raw string) []string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return DefaultPaymentAllowlist()
	}
	var hosts []string
	if err := json.Unmarshal([]byte(raw), &hosts); err != nil || len(hosts) == 0 {
		return DefaultPaymentAllowlist()
	}
	out := make([]string, 0, len(hosts))
	seen := map[string]bool{}
	for _, h := range hosts {
		h = normalizeAllowHost(h)
		if h == "" || seen[h] {
			continue
		}
		seen[h] = true
		out = append(out, h)
	}
	if len(out) == 0 {
		return DefaultPaymentAllowlist()
	}
	return out
}

func normalizeAllowHost(h string) string {
	h = strings.ToLower(strings.TrimSpace(h))
	h = strings.TrimPrefix(h, "*.")
	h = strings.TrimPrefix(h, "https://")
	h = strings.TrimPrefix(h, "http://")
	if i := strings.Index(h, "/"); i >= 0 {
		h = h[:i]
	}
	if i := strings.Index(h, ":"); i >= 0 {
		h = h[:i]
	}
	return strings.TrimSuffix(h, ".")
}

// HostOnPaymentAllowlist reports exact host or subdomain-of an allowlist entry.
func HostOnPaymentAllowlist(host string, allow []string) bool {
	host = normalizeAllowHost(host)
	if host == "" {
		return false
	}
	if len(allow) == 0 {
		allow = DefaultPaymentAllowlist()
	}
	for _, a := range allow {
		a = normalizeAllowHost(a)
		if a == "" {
			continue
		}
		if host == a || strings.HasSuffix(host, "."+a) {
			return true
		}
	}
	return false
}

// OriginHost extracts a lowercase hostname from an origin or URL.
func OriginHost(origin string) string {
	origin = strings.TrimSpace(origin)
	if origin == "" {
		return ""
	}
	if !strings.Contains(origin, "://") {
		origin = "https://" + origin
	}
	u, err := url.Parse(origin)
	if err != nil {
		return normalizeAllowHost(origin)
	}
	return strings.ToLower(u.Hostname())
}

// RegistrableDomain returns a compact eTLD+1 using the same public-suffix
// table as vault origin checks. Used for the contact-field overlay gate.
func RegistrableDomain(host string) string {
	host = strings.ToLower(strings.TrimSuffix(strings.TrimSpace(host), "."))
	if host == "" {
		return ""
	}
	if strings.Contains(host, ":") {
		host = OriginHost(host)
	}
	parts := strings.Split(host, ".")
	if len(parts) == 1 {
		return host
	}
	// Longest matching public suffix.
	for i := 0; i < len(parts)-1; i++ {
		suf := strings.Join(parts[i:], ".")
		if _, ok := publicSuffixes[suf]; ok {
			if i == 0 {
				return host
			}
			return strings.Join(parts[i-1:], ".")
		}
	}
	return parts[len(parts)-2] + "." + parts[len(parts)-1]
}

// SameSite reports whether two origins share an eTLD+1 (contact overlay gate).
func SameSite(originA, originB string) bool {
	a := RegistrableDomain(OriginHost(originA))
	b := RegistrableDomain(OriginHost(originB))
	return a != "" && a == b
}

// IsPaymentSecretKind is true for PAN and CVV (confirm + allowlist).
func IsPaymentSecretKind(kind string) bool {
	switch strings.ToLower(strings.TrimSpace(kind)) {
	case "card_number", "pan", "cvv", "cvc", "cc-number", "cc-csc":
		return true
	default:
		return false
	}
}

// IsCardFieldKind is true for fields that must land in an allowlisted processor frame.
func IsCardFieldKind(kind string) bool {
	switch strings.ToLower(strings.TrimSpace(kind)) {
	case "card_number", "pan", "cvv", "cvc", "cc-number", "cc-csc",
		"expiry", "cc-exp", "cc-exp-month", "cc-exp-year", "cc_name", "cc-name":
		return true
	default:
		return false
	}
}

// IsContactFieldKind is true for name/email/phone/address fields.
func IsContactFieldKind(kind string) bool {
	switch strings.ToLower(strings.TrimSpace(kind)) {
	case "name", "holder_name", "given-name", "family-name", "additional-name",
		"email", "phone", "tel",
		"address", "address-line1", "address-line2", "address-level1", "address-level2",
		"postal-code", "country", "street-address":
		return true
	default:
		return false
	}
}
