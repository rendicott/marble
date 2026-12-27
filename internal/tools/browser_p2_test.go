package tools

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/rendicott/marble/internal/browser"
)

func TestPeerLocalActVocabularyParity(t *testing.T) {
	cases := []string{
		`{"action":"click_button","text":"Save"}`,
		`{"action":"Click_Text","target":"Inbox","text":"Hello"}`,
		`{"action":"wait","text":"Inbox","x":1500}`,
		`{"action":"open","target":"https://example.com"}`,
		`{"computer_id":"c1","action":"eval","text":"document.title"}`,
		`{"action":"set_input_files","text":"/tmp/a.txt"}`,
	}
	for _, raw := range cases {
		local, err := browser.ParseActRequest(raw)
		if err != nil {
			t.Fatalf("local parse %s: %v", raw, err)
		}
		peer, err := browser.ParseActRequest(raw)
		if err != nil {
			t.Fatalf("peer parse %s: %v", raw, err)
		}
		if local != peer {
			t.Fatalf("parity mismatch for %s: local=%+v peer=%+v", raw, local, peer)
		}
		if !browser.ValidActAction(local.Action) {
			t.Fatalf("%s should be in the shared local vocabulary", local.Action)
		}
		if !browser.ValidPeerActAction(peer.Action) {
			t.Fatalf("%s should be in the peer vocabulary", peer.Action)
		}
	}

	gmail := `{"action":"open_gmail","text":"from:boss"}`
	req, err := browser.ParseActRequest(gmail)
	if err != nil {
		t.Fatal(err)
	}
	if browser.ValidActAction(req.Action) {
		t.Fatal("open_gmail must stay off the local path")
	}
	if err := browser.CheckPeerActAction(req.Action); err != nil {
		t.Fatalf("peer must keep open_gmail: %v", err)
	}

	cfg := browser.DefaultConfig()
	cfg.Enabled = true
	r := &Registry{Browser: browser.NewManager(t.TempDir(), cfg)}
	out := r.Execute("browser_act", gmail, &TurnContext{SessionID: "s"})
	if !strings.Contains(out, "error:") {
		t.Fatalf("local open_gmail should fail, got %s", out)
	}

	peerOut := r.Execute("computer_browser_act", gmail, &TurnContext{SessionID: "s"})
	if strings.Contains(peerOut, "unknown browser action") || strings.Contains(peerOut, "peer-only") {
		t.Fatalf("peer open_gmail must not be rejected as unknown: %s", peerOut)
	}
}

func TestPeerSnapshotAuthWallReuse(t *testing.T) {
	auth := annotatePeerBrowserResult("browser_snapshot", `{"url":"https://accounts.google.com/signin/v2","text":"Sign in"}`)
	if !strings.Contains(auth, "auth_wall") || !strings.Contains(auth, "computer_confirm") {
		t.Fatalf("peer snapshot should reuse auth-wall detector: %s", auth)
	}
	if strings.Contains(auth, "browser_handoff") {
		t.Fatalf("peer auth wall should point at computer_confirm, not local handoff: %s", auth)
	}

	bot := annotatePeerBrowserResult("browser_snapshot", "Powered and protected by Cloudflare bot_wall akam-sw")
	if strings.Contains(bot, "auth_wall") {
		t.Fatalf("bot_wall must not start Google handoff: %s", bot)
	}
	if !browser.IsBotWall(bot) {
		t.Fatalf("bot_wall detector missed: %s", bot)
	}

	leaky := annotatePeerBrowserResult("browser_snapshot", `Set-Cookie: sid=supersecret; Path=/`+"\n"+`document.cookie`)
	if strings.Contains(leaky, "supersecret") {
		t.Fatalf("peer snapshot scrub failed: %s", leaky)
	}

	body, _ := json.Marshal(map[string]string{"url": "https://example.com/", "text": "Couldn't sign you in"})
	got := annotatePeerBrowserResult("browser_snapshot", string(body))
	if !strings.Contains(got, "auth_wall") {
		t.Fatalf("body needle should fire on peer snapshot: %s", got)
	}
}

func TestPeerActRejectsUnknownBeforeTransport(t *testing.T) {
	r := &Registry{}
	out := r.Execute("computer_browser_act", `{"action":"screenshot"}`, &TurnContext{SessionID: "s"})
	if !strings.Contains(out, "unknown browser action") {
		t.Fatalf("expected shared vocabulary rejection, got %s", out)
	}
}
