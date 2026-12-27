package tools

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/rendicott/marble/internal/browser"
)

type p1FakeProc struct{ pid int }

func (p *p1FakeProc) PID() int    { return p.pid }
func (p *p1FakeProc) Kill() error { return nil }

type p1FakeChrome struct {
	srv   *httptest.Server
	mu    sync.Mutex
	url   string
	title string
	text  string
}

func startP1FakeChrome(t *testing.T) *p1FakeChrome {
	t.Helper()
	fc := &p1FakeChrome{url: "https://example.com/", title: "Example", text: "hello world"}
	mux := http.NewServeMux()
	mux.HandleFunc("/json/version", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]string{
			"Browser":              "FakeChrome/1.0",
			"webSocketDebuggerUrl": "ws" + strings.TrimPrefix(fc.srv.URL, "http") + "/devtools/page/1",
		})
	})
	mux.HandleFunc("/json/list", func(w http.ResponseWriter, r *http.Request) {
		fc.mu.Lock()
		defer fc.mu.Unlock()
		_ = json.NewEncoder(w).Encode([]map[string]string{{
			"id": "1", "type": "page", "title": fc.title, "url": fc.url,
			"webSocketDebuggerUrl": "ws" + strings.TrimPrefix(fc.srv.URL, "http") + "/devtools/page/1",
		}})
	})
	up := websocket.Upgrader{CheckOrigin: func(r *http.Request) bool { return true }}
	mux.HandleFunc("/devtools/page/1", func(w http.ResponseWriter, r *http.Request) {
		conn, err := up.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close()
		for {
			_, data, err := conn.ReadMessage()
			if err != nil {
				return
			}
			var msg struct {
				ID     int64                  `json:"id"`
				Method string                 `json:"method"`
				Params map[string]interface{} `json:"params"`
			}
			if json.Unmarshal(data, &msg) != nil {
				continue
			}
			result := map[string]interface{}{}
			switch msg.Method {
			case "Runtime.evaluate":
				expr, _ := msg.Params["expression"].(string)
				fc.mu.Lock()
				val := "ok"
				if strings.Contains(expr, "document.title") {
					b, _ := json.Marshal(map[string]interface{}{
						"title": fc.title, "url": fc.url, "text": fc.text, "buttons": []string{"Save"},
					})
					val = string(b)
				}
				fc.mu.Unlock()
				result = map[string]interface{}{
					"result": map[string]interface{}{"type": "string", "value": val},
				}
			case "Page.navigate", "Target.createTarget":
				if u, _ := msg.Params["url"].(string); u != "" {
					fc.mu.Lock()
					fc.url = u
					fc.mu.Unlock()
				}
			case "Network.getAllCookies":
				result = map[string]interface{}{"cookies": []map[string]string{}}
			}
			_ = conn.WriteJSON(map[string]interface{}{"id": msg.ID, "result": result})
		}
	})
	fc.srv = httptest.NewServer(mux)
	t.Cleanup(fc.srv.Close)
	return fc
}

type p1RewriteHTTP struct {
	base   string
	client *http.Client
}

type p1GateHTTP struct {
	ready *bool
	inner p1RewriteHTTP
}

func (g p1GateHTTP) Do(req *http.Request) (*http.Response, error) {
	if g.ready == nil || !*g.ready {
		return nil, errP1Down
	}
	return g.inner.Do(req)
}

var errP1Down = errP1("cdp down")

type errP1 string

func (e errP1) Error() string { return string(e) }

func (r p1RewriteHTTP) Do(req *http.Request) (*http.Response, error) {
	fu, err := http.NewRequest(req.Method, r.base+req.URL.Path, req.Body)
	if err != nil {
		return nil, err
	}
	fu = fu.WithContext(req.Context())
	return r.client.Do(fu)
}

func p1Registry(t *testing.T, fc *p1FakeChrome) *Registry {
	t.Helper()
	cfg := browser.DefaultConfig()
	cfg.Enabled = true
	cfg.Headless = true
	m := browser.NewManager(t.TempDir(), cfg)
	m.Display = ":0"
	m.LookPath = func(string) (string, error) { return "/fake/chrome", nil }
	ready := false
	m.HTTP = p1GateHTTP{ready: &ready, inner: p1RewriteHTTP{base: fc.srv.URL, client: fc.srv.Client()}}
	m.Raise = func() {}
	m.Launch = func(ctx context.Context, binary string, args []string) (browser.Process, error) {
		ready = true
		return &p1FakeProc{pid: 5}, nil
	}
	r := &Registry{
		Browser:        m,
		Confirms:       NewConfirmStore(),
		HandoffTimeout: 2 * time.Second,
		MaxResultChars: 32000,
	}
	r.ListPendingConfirms = func(sessionID string) []map[string]interface{} {
		return r.Confirms.ListPendingMaps(sessionID)
	}
	return r
}

func TestBrowserHandoffAcceptResumes(t *testing.T) {
	fc := startP1FakeChrome(t)
	fc.url = "https://accounts.google.com/signin"
	fc.text = "Couldn't sign you in"
	r := p1Registry(t, fc)
	tc := &TurnContext{SessionID: "sess-h"}
	if _, err := r.Browser.Ensure(context.Background(), "sess-h", "", false); err != nil {
		t.Fatal(err)
	}

	done := make(chan string, 1)
	go func() {
		done <- r.Execute("browser_handoff", `{"prompt":"please sign in"}`, tc)
	}()

	var id string
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		list := r.Confirms.List("sess-h")
		if len(list) == 1 {
			id = list[0].ID
			if list[0].Risk != "auth" {
				t.Fatalf("risk %s", list[0].Risk)
			}
			if !strings.Contains(list[0].Prompt, "marble") && !strings.Contains(list[0].Prompt, "profile") {
				t.Fatalf("prompt should name profile: %s", list[0].Prompt)
			}
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if id == "" {
		t.Fatal("handoff confirm never appeared")
	}
	fc.mu.Lock()
	fc.url = "https://mail.google.com/mail/u/0/#inbox"
	fc.text = "Inbox"
	fc.title = "Inbox"
	fc.mu.Unlock()
	if err := r.Confirms.Resolve(id, true); err != nil {
		t.Fatal(err)
	}
	select {
	case out := <-done:
		if !strings.Contains(out, `"accepted":true`) && !strings.Contains(out, `"accepted": true`) {
			t.Fatalf("accept result: %s", out)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("handoff did not resume after Accept")
	}
}

func TestBrowserHandoffDenyAndTimeout(t *testing.T) {
	fc := startP1FakeChrome(t)
	r := p1Registry(t, fc)
	tc := &TurnContext{SessionID: "sess-d"}
	if _, err := r.Browser.Ensure(context.Background(), "sess-d", "", false); err != nil {
		t.Fatal(err)
	}

	done := make(chan string, 1)
	go func() {
		done <- r.Execute("browser_handoff", `{"prompt":"login"}`, tc)
	}()
	var id string
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		list := r.Confirms.List("sess-d")
		if len(list) == 1 {
			id = list[0].ID
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if id == "" {
		t.Fatal("no pending confirm")
	}
	if err := r.Confirms.Resolve(id, false); err != nil {
		t.Fatal(err)
	}
	select {
	case out := <-done:
		if !strings.Contains(out, `"accepted":false`) && !strings.Contains(out, `"accepted": false`) {
			t.Fatalf("deny result: %s", out)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("deny did not return")
	}

	r.HandoffTimeout = 80 * time.Millisecond
	out := r.Execute("browser_handoff", `{"prompt":"login again"}`, tc)
	if !strings.Contains(out, `"accepted":false`) && !strings.Contains(out, `"accepted": false`) {
		t.Fatalf("timeout result: %s", out)
	}
}

func TestBrowserProfileSelectRejectsUnknown(t *testing.T) {
	fc := startP1FakeChrome(t)
	r := p1Registry(t, fc)
	out := r.Execute("browser_profile", `{"action":"select","profile":"not-a-real-profile"}`, &TurnContext{SessionID: "s"})
	if !strings.Contains(out, "error:") || !strings.Contains(out, "unknown") {
		t.Fatalf("expected unknown profile error, got %s", out)
	}
	var selected string
	r.SetSessionBrowserProfile = func(sessionID, profile string) error {
		selected = profile
		return nil
	}
	out = r.Execute("browser_profile", `{"action":"select","profile":"marble"}`, &TurnContext{SessionID: "s"})
	if strings.Contains(out, "error:") {
		t.Fatalf("select marble: %s", out)
	}
	if selected != "marble" {
		t.Fatalf("selected %q", selected)
	}
}

func TestPendingHandoffBlocksBrowserMutators(t *testing.T) {
	r := &Registry{ThrashSet: true, Confirms: NewConfirmStore()}
	r.ListPendingConfirms = func(sessionID string) []map[string]interface{} {
		return r.Confirms.ListPendingMaps(sessionID)
	}
	r.Confirms.Put(HarnessConfirm{
		ID: "h1", SessionID: "s", Prompt: "login", Risk: "auth",
		ExpiresAt: time.Now().Add(time.Minute), Source: "browser_handoff",
	})
	tc := &TurnContext{SessionID: "s", Thrash: &ThrashState{}}
	if err := r.preflightThrash("browser_act", `{"action":"click_button","text":"Save"}`, tc); err == nil || !strings.Contains(err.Error(), "pending confirmation") {
		t.Fatalf("browser_act should be blocked, got %v", err)
	}
	if err := r.preflightThrash("browser_open", `{"url":"https://example.com"}`, tc); err == nil {
		t.Fatal("browser_open should be blocked")
	}
	if err := r.preflightThrash("browser_handoff", `{"prompt":"x"}`, tc); err != nil {
		t.Fatalf("browser_handoff itself must not be blocked: %v", err)
	}
}

func TestBrowserOpenAuthWallHint(t *testing.T) {
	fc := startP1FakeChrome(t)
	r := p1Registry(t, fc)
	tc := &TurnContext{SessionID: "s"}
	if out := r.Execute("browser_ensure", `{}`, tc); strings.Contains(out, "error:") {
		t.Fatal(out)
	}
	out := r.Execute("browser_open", `{"url":"https://accounts.google.com/signin/v2"}`, tc)
	if !strings.Contains(out, "auth_wall") || !strings.Contains(out, "browser_handoff") {
		t.Fatalf("expected auth_wall hint, got %s", out)
	}
	fc.mu.Lock()
	fc.url = "https://shop.example/"
	fc.text = "Powered and protected by Cloudflare bot_wall akam-sw"
	fc.mu.Unlock()
	snap := r.Execute("browser_snapshot", `{}`, tc)
	if strings.Contains(snap, "auth_wall") {
		t.Fatalf("bot_wall must not trigger Google handoff: %s", snap)
	}
	if !strings.Contains(snap, "bot_wall") {
		t.Fatalf("bot_wall warning missing: %s", snap)
	}
}
