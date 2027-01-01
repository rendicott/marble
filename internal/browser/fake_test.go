package browser

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/gorilla/websocket"
)

type fakeProc struct {
	pid    int
	mu     sync.Mutex
	killed bool
	exited chan struct{}
}

func (p *fakeProc) PID() int { return p.pid }
func (p *fakeProc) Exited() <-chan struct{} {
	if p == nil || p.exited == nil {
		c := make(chan struct{})
		close(c)
		return c
	}
	return p.exited
}
func (p *fakeProc) Kill() error {
	if p == nil {
		return nil
	}
	p.mu.Lock()
	p.killed = true
	p.mu.Unlock()
	select {
	case <-p.Exited():
	default:
		if p.exited != nil {
			close(p.exited)
		}
	}
	return nil
}
func (p *fakeProc) wasKilled() bool {
	if p == nil {
		return false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.killed
}

type fakeCDPCall struct {
	Method string
	Params map[string]interface{}
}

type fakePage struct {
	ID       string
	Title    string
	URL      string
	Text     string
	OpenerID string
}

type fakeChrome struct {
	srv       *httptest.Server
	mu        sync.Mutex
	url       string
	title     string
	text      string
	evalVal   string
	shotB64   string
	shotW     int
	shotH     int
	calls     []fakeCDPCall
	typed     string
	native    string
	pages     []fakePage
	activated string
	nextID    int
}

func startFakeChrome(t *testing.T) *fakeChrome {
	t.Helper()
	fc := &fakeChrome{url: "https://example.com/", title: "Example", text: "hello world", evalVal: `"ok"`, nextID: 2}
	fc.pages = []fakePage{{ID: "1", Title: fc.title, URL: fc.url, Text: fc.text}}
	fc.shotW, fc.shotH = 2, 3
	fc.shotB64 = tinyShotPNGBase64(t, fc.shotW, fc.shotH)
	mux := http.NewServeMux()
	mux.HandleFunc("/json/version", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]string{
			"Browser":              "FakeChrome/1.0",
			"webSocketDebuggerUrl": "ws" + strings.TrimPrefix(fc.srv.URL, "http") + "/devtools/browser",
		})
	})
	mux.HandleFunc("/json/list", func(w http.ResponseWriter, r *http.Request) {
		fc.mu.Lock()
		defer fc.mu.Unlock()
		fc.syncPrimaryLocked()
		rows := make([]map[string]string, 0, len(fc.pages))
		wsBase := "ws" + strings.TrimPrefix(fc.srv.URL, "http")
		for _, p := range fc.pages {
			row := map[string]string{
				"id":                   p.ID,
				"type":                 "page",
				"title":                p.Title,
				"url":                  p.URL,
				"webSocketDebuggerUrl": wsBase + "/devtools/page/" + p.ID,
			}
			if p.OpenerID != "" {
				row["openerId"] = p.OpenerID
			}
			rows = append(rows, row)
		}
		_ = json.NewEncoder(w).Encode(rows)
	})
	up := websocket.Upgrader{CheckOrigin: func(r *http.Request) bool { return true }}
	handleWS := func(pageID string, browserLevel bool) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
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
				fc.mu.Lock()
				fc.calls = append(fc.calls, fakeCDPCall{Method: msg.Method, Params: msg.Params})
				fc.syncPrimaryLocked()
				fc.mu.Unlock()
				switch msg.Method {
				case "Target.getTargets":
					fc.mu.Lock()
					infos := make([]map[string]interface{}, 0, len(fc.pages))
					for _, p := range fc.pages {
						info := map[string]interface{}{
							"targetId": p.ID, "type": "page", "title": p.Title, "url": p.URL, "attached": true,
						}
						if p.OpenerID != "" {
							info["openerId"] = p.OpenerID
						}
						infos = append(infos, info)
					}
					fc.mu.Unlock()
					result = map[string]interface{}{"targetInfos": infos}
				case "Target.activateTarget":
					id, _ := msg.Params["targetId"].(string)
					fc.mu.Lock()
					fc.activated = id
					fc.mu.Unlock()
				case "Target.createTarget":
					u, _ := msg.Params["url"].(string)
					fc.mu.Lock()
					id := fmtNextID(fc)
					fc.pages = append(fc.pages, fakePage{ID: id, Title: "New Tab", URL: u, Text: "new tab " + id})
					fc.mu.Unlock()
					result = map[string]interface{}{"targetId": id}
				case "Runtime.evaluate":
					expr, _ := msg.Params["expression"].(string)
					fc.mu.Lock()
					val := fc.evalResultFor(pageID, expr)
					fc.mu.Unlock()
					result = map[string]interface{}{
						"result": map[string]interface{}{"type": "string", "value": val},
					}
				case "Page.getFrameTree":
					fc.mu.Lock()
					u := fc.url
					fc.mu.Unlock()
					origin := u
					if i := strings.Index(u, "://"); i >= 0 {
						rest := u[i+3:]
						host := rest
						if j := strings.Index(rest, "/"); j >= 0 {
							host = rest[:j]
						}
						origin = u[:i+3] + host
					}
					result = map[string]interface{}{
						"frameTree": map[string]interface{}{
							"frame": map[string]interface{}{
								"id": "main", "url": u, "securityOrigin": origin,
							},
						},
					}
				case "Page.createIsolatedWorld":
					result = map[string]interface{}{"executionContextId": 7}
				case "Page.enable", "Runtime.enable", "Target.setAutoAttach":
				case "Page.navigate":
					if u, _ := msg.Params["url"].(string); u != "" {
						fc.mu.Lock()
						fc.setPageURLLocked(pageID, u)
						fc.mu.Unlock()
					}
				case "Network.getAllCookies":
					result = map[string]interface{}{
						"cookies": []map[string]string{
							{"name": "sid", "value": "SECRETCOOKIEVALUE", "domain": ".example.com"},
						},
					}
				case "Page.captureScreenshot":
					fc.mu.Lock()
					result = map[string]interface{}{"data": fc.shotB64}
					fc.mu.Unlock()
				case "Input.insertText":
					if typed, _ := msg.Params["text"].(string); typed != "" {
						fc.mu.Lock()
						fc.typed = typed
						fc.mu.Unlock()
					}
				case "Input.dispatchKeyEvent":
					typ, _ := msg.Params["type"].(string)
					if typ == "char" {
						if ch, _ := msg.Params["text"].(string); ch != "" {
							fc.mu.Lock()
							fc.native += ch
							fc.mu.Unlock()
						}
					}
				case "Target.closeTarget":
				case "Page.bringToFront":
					fc.mu.Lock()
					fc.activated = pageID
					fc.mu.Unlock()
				}
				_ = browserLevel
				_ = conn.WriteJSON(map[string]interface{}{"id": msg.ID, "result": result})
			}
		}
	}
	mux.HandleFunc("/devtools/browser", handleWS("", true))
	mux.HandleFunc("/devtools/page/", func(w http.ResponseWriter, r *http.Request) {
		id := strings.TrimPrefix(r.URL.Path, "/devtools/page/")
		handleWS(id, false)(w, r)
	})
	fc.srv = httptest.NewServer(mux)
	t.Cleanup(fc.srv.Close)
	return fc
}

func fmtNextID(fc *fakeChrome) string {
	id := fc.nextID
	fc.nextID++
	return itoa(id)
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b [16]byte
	i := len(b)
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	return string(b[i:])
}

func (fc *fakeChrome) syncPrimaryLocked() {
	if len(fc.pages) == 0 {
		fc.pages = []fakePage{{ID: "1", Title: fc.title, URL: fc.url, Text: fc.text}}
		return
	}
	for i := range fc.pages {
		if fc.pages[i].ID == "1" {
			fc.pages[i].Title = fc.title
			fc.pages[i].URL = fc.url
			fc.pages[i].Text = fc.text
			return
		}
	}
}

func (fc *fakeChrome) setPageURLLocked(pageID, u string) {
	if pageID == "" || pageID == "1" {
		fc.url = u
	}
	for i := range fc.pages {
		if fc.pages[i].ID == pageID || (pageID == "" && fc.pages[i].ID == "1") {
			fc.pages[i].URL = u
			return
		}
	}
}

func (fc *fakeChrome) addPage(p fakePage) {
	fc.mu.Lock()
	defer fc.mu.Unlock()
	fc.syncPrimaryLocked()
	fc.pages = append(fc.pages, p)
	if n := atoiSafe(p.ID); n >= fc.nextID {
		fc.nextID = n + 1
	}
}

func atoiSafe(s string) int {
	n := 0
	for _, c := range s {
		if c < '0' || c > '9' {
			return 0
		}
		n = n*10 + int(c-'0')
	}
	return n
}

func (fc *fakeChrome) evalResult(expr string) string {
	return fc.evalResultFor("1", expr)
}

func (fc *fakeChrome) evalResultFor(pageID, expr string) string {
	title, url, text := fc.title, fc.url, fc.text
	for _, p := range fc.pages {
		if p.ID == pageID || (pageID == "" && p.ID == "1") {
			title, url, text = p.Title, p.URL, p.Text
			break
		}
	}
	switch {
	case strings.Contains(expr, "document.title"):
		b, _ := json.Marshal(map[string]interface{}{
			"title": title, "url": url, "text": text, "buttons": []string{"Save"},
		})
		return string(b)
	case strings.Contains(expr, "info.ok") || strings.Contains(expr, "selector_found"):
		return `{"ok":true,"url":"` + url + `"}`
	case strings.Contains(expr, "candidates"):
		return `{"ok":true,"preview":"Save"}`
	case strings.Contains(expr, "#identifierId"):
		return "ok"
	case strings.Contains(expr, "activeElement"):
		return "ok"
	case strings.Contains(expr, "autocomplete") && strings.Contains(expr, "querySelectorAll"):
		origin := url
		if i := strings.Index(url, "://"); i >= 0 {
			rest := url[i+3:]
			host := rest
			if j := strings.Index(rest, "/"); j >= 0 {
				host = rest[:j]
			}
			origin = url[:i+3] + host
		}
		payload := map[string]interface{}{
			"origin": origin,
			"href":   url,
			"active": "#cardnumber",
			"fields": []map[string]string{
				{"autocomplete": "cc-number", "name": "cardnumber", "id": "cardnumber", "selector": "#cardnumber"},
				{"autocomplete": "cc-csc", "name": "cvc", "id": "cvc", "selector": "#cvc"},
				{"autocomplete": "cc-exp", "name": "exp", "id": "exp", "selector": "#exp"},
				{"autocomplete": "given-name", "name": "first", "id": "first", "selector": "#first"},
			},
		}
		b, _ := json.Marshal(payload)
		return string(b)
	case strings.Contains(expr, "querySelector"):
		if strings.Contains(expr, "not_found") || strings.Contains(expr, "el.focus") {
			return "ok"
		}
		return `{"ok":true}`
	default:
		if fc.evalVal != "" {
			return strings.Trim(fc.evalVal, `"`)
		}
		return "ok"
	}
}

func (fc *fakeChrome) endpoint() string { return fc.srv.URL }

func (fc *fakeChrome) snapshotCalls() []fakeCDPCall {
	fc.mu.Lock()
	defer fc.mu.Unlock()
	out := make([]fakeCDPCall, len(fc.calls))
	copy(out, fc.calls)
	return out
}

func tinyShotPNGBase64(t *testing.T, w, h int) string {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	img.Set(0, 0, color.RGBA{R: 40, G: 80, B: 120, A: 255})
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return base64.StdEncoding.EncodeToString(buf.Bytes())
}

func testManager(t *testing.T, mem string, fc *fakeChrome) *Manager {
	t.Helper()
	cfg := DefaultConfig()
	cfg.Enabled = true
	cfg.Headless = true
	m := NewManager(mem, cfg)
	m.Display = ":0"
	m.LookPath = func(name string) (string, error) { return "/fake/" + name, nil }
	m.Launch = func(ctx context.Context, binary string, args []string) (Process, error) {
		return &fakeProc{pid: 4242}, nil
	}
	if fc != nil {
		m.HTTP = fc.srv.Client()
		// Point CDP at the fake server regardless of the ephemeral port Chrome would have used.
		origLaunch := m.Launch
		m.Launch = func(ctx context.Context, binary string, args []string) (Process, error) {
			return origLaunch(ctx, binary, args)
		}
	}
	return m
}

// bindFake makes Ensure talk to fc by rewriting probe/wait through a custom HTTP
// client whose requests to any 127.0.0.1 port are sent to the fake server.
type rewriteHTTP struct {
	base   string
	client *http.Client
}

// gateHTTP fails probes until Chrome has been launched (rewriteHTTP otherwise
// makes every loopback port look live).
type gateHTTP struct {
	ready *bool
	inner rewriteHTTP
}

func (g gateHTTP) Do(req *http.Request) (*http.Response, error) {
	if g.ready == nil || !*g.ready {
		return nil, errCDPDown
	}
	return g.inner.Do(req)
}

var errCDPDown = errString("cdp down")

type errString string

func (e errString) Error() string { return string(e) }

func (r rewriteHTTP) Do(req *http.Request) (*http.Response, error) {
	u := *req.URL
	// keep path; swap host to fake server
	fu, err := http.NewRequest(req.Method, r.base+u.Path, req.Body)
	if err != nil {
		return nil, err
	}
	fu = fu.WithContext(req.Context())
	return r.client.Do(fu)
}
