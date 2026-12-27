package browser

import (
	"net/url"
	"strings"
)

// Auth-wall detector strings (ADR-0044 §4). Bot-wall strings stay separate.
var authWallBodyNeedles = []string{
	"couldn't sign you in",
	"couldn’t sign you in",
	"this browser or app may not be secure",
	"signin/rejected",
	"verify it's you",
	"verify it’s you",
}

var botWallNeedles = []string{
	"bot_wall",
	"akam-sw",
	"akamserviceworker",
	"powered and protected by",
}

// IsBotWall reports peer/local bot-wall interstitial text. These must not
// start a Google login handoff.
func IsBotWall(text string) bool {
	low := strings.ToLower(text)
	for _, n := range botWallNeedles {
		if strings.Contains(low, n) {
			return true
		}
	}
	return false
}

// IsAuthWall reports a Google / human-login wall from URL and/or snapshot body.
// Bot-wall pages return false even if they mention sign-in.
func IsAuthWall(pageURL, body string) bool {
	if IsBotWall(body) || IsBotWall(pageURL) {
		return false
	}
	if urlLooksLikeAuthWall(pageURL) {
		return true
	}
	low := strings.ToLower(body)
	for _, n := range authWallBodyNeedles {
		if strings.Contains(low, n) {
			return true
		}
	}
	if looksLikePasskeyPrompt(low) {
		return true
	}
	return false
}

func urlLooksLikeAuthWall(raw string) bool {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return false
	}
	u, err := url.Parse(raw)
	if err != nil {
		low := strings.ToLower(raw)
		return strings.Contains(low, "accounts.google.com") || strings.Contains(low, "/signin/")
	}
	host := strings.ToLower(u.Hostname())
	if host == "accounts.google.com" {
		return true
	}
	path := strings.ToLower(u.Path)
	return strings.Contains(path, "/signin/")
}

func looksLikePasskeyPrompt(low string) bool {
	if low == "" {
		return false
	}
	needles := []string{
		"webauthn",
		"passkey",
		"use your passkey",
		"security key",
		"windows hello",
		"touch your security key",
	}
	for _, n := range needles {
		if strings.Contains(low, n) {
			return true
		}
	}
	return false
}

// AuthWallHint is appended to tool results when a Google/human wall is detected.
const AuthWallHint = "auth_wall — Google/human sign-in wall. STOP typing credentials. Call browser_handoff so the operator can finish login in the headful profile window."

// PeerAuthWallHint is the peer analogue: human login uses computer_confirm.
const PeerAuthWallHint = "auth_wall — Google/human sign-in wall. STOP typing credentials. Call computer_confirm so the operator can finish login on the peer."

// AnnotatePeerBrowserText scrubs cookies/storage and reuses local auth-wall
// and bot-wall detectors on a peer snapshot or act result. Bot walls do not
// start a Google handoff.
func AnnotatePeerBrowserText(pageURL, text string) string {
	text = ScrubResult(text)
	if text == "" {
		return text
	}
	if IsBotWall(text) || IsBotWall(pageURL) {
		return text
	}
	if IsAuthWall(pageURL, text) && !strings.Contains(text, "auth_wall") {
		text += "\n// WARNING: " + PeerAuthWallHint
	}
	return text
}
