package model

import (
	"context"
	"errors"
	"net"
	"strconv"
	"strings"
)

// LooksLikeUnavailable reports whether err is a provider/model availability
// failure: timeout, connection error, 5xx, 404 model-gone, or auth/rate-limit
// on that model. User-content errors (generic 400, context length) return false.
func LooksLikeUnavailable(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, context.Canceled) {
		return false
	}
	var cle *ContextLimitError
	if errors.As(err, &cle) {
		return false
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	var ne net.Error
	if errors.As(err, &ne) {
		return true
	}

	msg := err.Error()
	low := strings.ToLower(msg)

	if status, ok := httpStatusFromModelErr(msg); ok {
		switch {
		case status == 401 || status == 403 || status == 404 || status == 408 || status == 429:
			return true
		case status >= 500 && status <= 599:
			return true
		case status == 400:
			return looksLikeModelGone(low)
		default:
			return looksLikeModelGone(low)
		}
	}

	if strings.Contains(low, "model request:") {
		return true
	}
	if looksLikeModelGone(low) {
		return true
	}
	if strings.Contains(low, "connection refused") ||
		strings.Contains(low, "connection reset") ||
		strings.Contains(low, "no such host") ||
		strings.Contains(low, "network is unreachable") ||
		strings.Contains(low, "i/o timeout") ||
		strings.Contains(low, "tls handshake") ||
		strings.Contains(low, "unexpected eof") ||
		strings.Contains(low, "broken pipe") {
		return true
	}
	if strings.Contains(low, "model returned no choices") {
		return true
	}
	return false
}

func httpStatusFromModelErr(msg string) (int, bool) {
	const p = "model HTTP "
	i := strings.Index(msg, p)
	if i < 0 {
		return 0, false
	}
	rest := msg[i+len(p):]
	n := 0
	for n < len(rest) && rest[n] >= '0' && rest[n] <= '9' {
		n++
	}
	if n == 0 {
		return 0, false
	}
	status, err := strconv.Atoi(rest[:n])
	if err != nil {
		return 0, false
	}
	return status, true
}

func looksLikeModelGone(low string) bool {
	needles := []string{
		"no longer available",
		"model not found",
		"model_not_found",
		"does not exist",
		"no endpoints found",
		"not a valid model",
		"unknown model",
		"invalid model",
		"is not available",
		"model is unavailable",
		"no allowed providers",
	}
	for _, n := range needles {
		if strings.Contains(low, n) {
			return true
		}
	}
	return false
}
