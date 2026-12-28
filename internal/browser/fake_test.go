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
}

func (p *fakeProc) PID() int { return p.pid }
func (p *fakeProc) Kill() error {
	if p == nil {
		return nil
	}
	p.mu.Lock()
	p.killed = true
	p.mu.Unlock()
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

type fakeChrome struct {
	srv     *httptest.Server
	mu      sync.Mutex
	url     string
	title   string
	text    string
	evalVal string
	shotB64 string
	shotW   int
	shotH   int
	calls   []fakeCDPCall
	typed   string
}

func startFakeChrome(t *testing.T) *fakeChrome {
	t.Helper()
	fc := &fakeChrome{url: "https://example.com/", title: "Example", text: "hello world", evalVal: `"ok"`}
	fc.shotW, fc.shotH = 2, 3
	fc.shotB64 = tinyShotPNGBase64(t, fc.shotW, fc.shotH)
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
			"id":                   "1",
			"type":                 "page",
			"title":                fc.title,
			"url":                  fc.url,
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
			fc.mu.Lock()
			fc.calls = append(fc.calls, fakeCDPCall{Method: msg.Method, Params: msg.Params})
			fc.mu.Unlock()
			switch msg.Method {
			case "Runtime.evaluate":
				expr, _ := msg.Params["expression"].(string)
				fc.mu.Lock()
				val := fc.evalResult(expr)
				fc.mu.Unlock()
				result = map[string]interface{}{
					"result": map[string]interface{}{"type": "string", "value": val},
				}
			case "Page.navigate":
				if u, _ := msg.Params["url"].(string); u != "" {
					fc.mu.Lock()
					fc.url = u
					fc.mu.Unlock()
				}
			case "Target.createTarget":
				if u, _ := msg.Params["url"].(string); u != "" {
					fc.mu.Lock()
					fc.url = u
					fc.mu.Unlock()
				}
				result = map[string]interface{}{"targetId": "2"}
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
				if t, _ := msg.Params["text"].(string); t != "" {
					fc.mu.Lock()
					fc.typed = t
					fc.mu.Unlock()
				}
			}
			_ = conn.WriteJSON(map[string]interface{}{"id": msg.ID, "result": result})
		}
	})
	fc.srv = httptest.NewServer(mux)
	t.Cleanup(fc.srv.Close)
	return fc
}

func (fc *fakeChrome) evalResult(expr string) string {
	switch {
	case strings.Contains(expr, "document.title"):
		b, _ := json.Marshal(map[string]interface{}{
			"title": fc.title, "url": fc.url, "text": fc.text, "buttons": []string{"Save"},
		})
		return string(b)
	case strings.Contains(expr, "info.ok") || strings.Contains(expr, "selector_found"):
		return `{"ok":true,"url":"` + fc.url + `"}`
	case strings.Contains(expr, "candidates"):
		return `{"ok":true,"preview":"Save"}`
	case strings.Contains(expr, "#identifierId"):
		return "ok"
	case strings.Contains(expr, "querySelector"):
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
