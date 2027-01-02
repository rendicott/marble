package model

import (
	"context"
	"errors"
	"fmt"
	"testing"
)

func TestLooksLikeUnavailable(t *testing.T) {
	cases := []struct {
		err  error
		want bool
	}{
		{nil, false},
		{context.Canceled, false},
		{context.DeadlineExceeded, true},
		{fmt.Errorf("model request: %w", context.DeadlineExceeded), true},
		{fmt.Errorf("model HTTP 503: upstream"), true},
		{fmt.Errorf("model HTTP 502: bad gateway"), true},
		{fmt.Errorf("model HTTP 404: No endpoints found for foo"), true},
		{fmt.Errorf("model HTTP 401: unauthorized"), true},
		{fmt.Errorf("model HTTP 429: rate limited"), true},
		{fmt.Errorf("model HTTP 400: this model is no longer available"), true},
		{fmt.Errorf("model HTTP 400: invalid temperature"), false},
		{&ContextLimitError{Status: 400, Raw: "maximum context length is 8"}, false},
		{fmt.Errorf("model HTTP 400: maximum context length is 8192"), false},
		{errors.New("decode response: unexpected"), false},
		{fmt.Errorf("model request: dial tcp 127.0.0.1:9: connection refused"), true},
		{fmt.Errorf("model returned no choices"), true},
	}
	for _, c := range cases {
		if got := LooksLikeUnavailable(c.err); got != c.want {
			t.Errorf("LooksLikeUnavailable(%v)=%v want %v", c.err, got, c.want)
		}
	}
}
