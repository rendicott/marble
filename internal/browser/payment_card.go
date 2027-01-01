package browser

import (
	"strings"
	"unicode"
)

// NormalizePAN strips spaces and dashes. Empty if any non-digit remains.
func NormalizePAN(pan string) string {
	var b strings.Builder
	for _, r := range pan {
		if r == ' ' || r == '-' {
			continue
		}
		if !unicode.IsDigit(r) {
			return ""
		}
		b.WriteRune(r)
	}
	s := b.String()
	if len(s) < 12 || len(s) > 19 {
		return ""
	}
	return s
}

// CardLast4 returns the last four digits of a normalized PAN.
func CardLast4(pan string) string {
	pan = NormalizePAN(pan)
	if len(pan) < 4 {
		return ""
	}
	return pan[len(pan)-4:]
}

// CardBrand guesses a brand from the PAN prefix.
func CardBrand(pan string) string {
	pan = NormalizePAN(pan)
	if pan == "" {
		return ""
	}
	switch {
	case strings.HasPrefix(pan, "4"):
		return "Visa"
	case strings.HasPrefix(pan, "34") || strings.HasPrefix(pan, "37"):
		return "Amex"
	case strings.HasPrefix(pan, "6011") || strings.HasPrefix(pan, "65"):
		return "Discover"
	case len(pan) >= 2:
		n := pan[:2]
		if n >= "51" && n <= "55" {
			return "Mastercard"
		}
		if len(pan) >= 4 {
			p4 := pan[:4]
			if p4 >= "2221" && p4 <= "2720" {
				return "Mastercard"
			}
		}
	}
	return "Card"
}

// MaskPAN never returns digits beyond last4 branding helpers.
func MaskPAN(pan string) string {
	last4 := CardLast4(pan)
	if last4 == "" {
		return ""
	}
	return "••••" + last4
}
