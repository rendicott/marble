package browser

import (
	"context"
	"strings"
	"testing"
)

func TestDriverInterfaceLocalCDP(t *testing.T) {
	mem := t.TempDir()
	fc := startFakeChrome(t)
	cfg := DefaultConfig()
	cfg.Enabled = true
	cfg.Headless = true
	m := NewManager(mem, cfg)
	m.Display = ":0"
	m.LookPath = func(string) (string, error) { return "/fake/chrome", nil }
	m.HTTP = rewriteHTTP{base: fc.endpoint(), client: fc.srv.Client()}
	m.Launch = func(ctx context.Context, binary string, args []string) (Process, error) {
		return &fakeProc{pid: 21}, nil
	}

	var d Driver = m
	res, err := d.Ensure(context.Background(), "s", "", false)
	if err != nil {
		t.Fatal(err)
	}
	if res.Profile != "marble" || res.Endpoint == "" {
		t.Fatalf("ensure result %+v", res)
	}

	tabs, err := d.Tabs(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(tabs) == 0 || tabs[0].URL == "" {
		t.Fatalf("tabs %+v", tabs)
	}

	opened, err := d.Open(context.Background(), "https://example.com/docs", false)
	if err != nil {
		t.Fatal(err)
	}
	if opened != "https://example.com/docs" {
		t.Fatalf("opened %s", opened)
	}

	snap, err := d.Snapshot(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(snap, "active_page") || !strings.Contains(snap, "hello world") {
		t.Fatalf("snapshot %s", snap)
	}

	out, err := d.Act(context.Background(), "click_button", "", "Save", 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "click_button") {
		t.Fatalf("act %s", out)
	}
}

func TestParseActRequestSharedVocabulary(t *testing.T) {
	raw := `{"computer_id":"peer-1","action":"Click_Button","target":"#save","text":"Save","x":3,"y":4}`
	req, err := ParseActRequest(raw)
	if err != nil {
		t.Fatal(err)
	}
	if req.Action != "click_button" || req.Target != "#save" || req.Text != "Save" || req.X != 3 || req.Y != 4 {
		t.Fatalf("parsed %+v", req)
	}
	if !ValidActAction(req.Action) || !ValidPeerActAction(req.Action) {
		t.Fatal("click_button must be valid on both paths")
	}
	if ValidActAction("open_gmail") {
		t.Fatal("open_gmail stays peer-only")
	}
	if !ValidPeerActAction("open_gmail") || !ValidPeerActAction("search_gmail") {
		t.Fatal("peer Gmail helpers must stay valid")
	}
	if err := CheckPeerActAction("nope"); err == nil {
		t.Fatal("unknown peer action should fail")
	}
}
