package browser

import "testing"

func TestAuthWallDetector(t *testing.T) {
	cases := []struct {
		url, body string
		want      bool
	}{
		{"https://accounts.google.com/o/oauth2/auth", "hello", true},
		{"https://mail.google.com/signin/v2/challenge", "inbox", true},
		{"https://example.com/", "Couldn't sign you in", true},
		{"https://example.com/", "This browser or app may not be secure", true},
		{"https://example.com/", "redirect to signin/rejected", true},
		{"https://example.com/", "Verify it's you", true},
		{"https://example.com/", "Use your passkey to continue", true},
		{"https://example.com/", "WebAuthn prompt", true},
		{"https://example.com/", "hello world", false},
		{"https://example.com/", "bot_wall interstitial akam-sw", false},
		{"https://accounts.google.com/", "Powered and protected by Cloudflare bot_wall", false},
		{"https://shop.example/", "akam-sw challenge", false},
	}
	for _, c := range cases {
		got := IsAuthWall(c.url, c.body)
		if got != c.want {
			t.Errorf("IsAuthWall(%q, %q)=%v want %v", c.url, c.body, got, c.want)
		}
	}
	if !IsBotWall("WARNING: bot_wall interstitial") {
		t.Fatal("bot_wall string")
	}
	if IsAuthWall("https://example.com/", "WARNING: bot_wall interstitial") {
		t.Fatal("bot_wall must not fire Google handoff")
	}
}
