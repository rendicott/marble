package browser

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gorilla/websocket"
)

// VersionInfo is Chrome's GET /json/version payload.
type VersionInfo struct {
	Browser              string `json:"Browser"`
	ProtocolVersion      string `json:"Protocol-Version"`
	UserAgent            string `json:"User-Agent"`
	WebSocketDebuggerURL string `json:"webSocketDebuggerUrl"`
}

// Tab is one CDP page target. ID is the stable CDP targetId.
type Tab struct {
	ID       string `json:"id"`
	Type     string `json:"type"`
	Title    string `json:"title"`
	URL      string `json:"url"`
	WSURL    string `json:"webSocketDebuggerUrl"`
	OpenerID string `json:"openerId,omitempty"`
}

// targetInfo is Chrome's Target.TargetInfo (browser-level Target.getTargets).
type targetInfo struct {
	TargetID string `json:"targetId"`
	Type     string `json:"type"`
	Title    string `json:"title"`
	URL      string `json:"url"`
	OpenerID string `json:"openerId"`
	Attached bool   `json:"attached"`
}

// HTTPDoer is the injected HTTP client used for /json/version and /json/list.
type HTTPDoer interface {
	Do(req *http.Request) (*http.Response, error)
}

// DialFunc opens a CDP websocket.
type DialFunc func(ctx context.Context, wsURL string) (*cdpSession, error)

type cdpSession struct {
	ws     *websocket.Conn
	next   int64
	mu     sync.Mutex
	wait   map[int64]chan cdpResp
	events []cdpResp
}

type cdpResp struct {
	ID     int64           `json:"id"`
	Result json.RawMessage `json:"result"`
	Error  *struct {
		Message string `json:"message"`
		Code    int    `json:"code"`
	} `json:"error"`
	Method string          `json:"method"`
	Params json.RawMessage `json:"params"`
}

func defaultHTTP() HTTPDoer {
	return &http.Client{Timeout: 3 * time.Second}
}

func fetchVersion(ctx context.Context, client HTTPDoer, endpoint string) (VersionInfo, error) {
	var info VersionInfo
	endpoint = strings.TrimRight(strings.TrimSpace(endpoint), "/")
	if !strings.HasPrefix(endpoint, "http://") && !strings.HasPrefix(endpoint, "https://") {
		endpoint = "http://" + endpoint
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint+"/json/version", nil)
	if err != nil {
		return info, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return info, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return info, fmt.Errorf("cdp /json/version status %d", resp.StatusCode)
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return info, err
	}
	if err := json.Unmarshal(b, &info); err != nil {
		return info, err
	}
	return info, nil
}

func fetchTabs(ctx context.Context, client HTTPDoer, endpoint string) ([]Tab, error) {
	endpoint = strings.TrimRight(strings.TrimSpace(endpoint), "/")
	if !strings.HasPrefix(endpoint, "http://") && !strings.HasPrefix(endpoint, "https://") {
		endpoint = "http://" + endpoint
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint+"/json/list", nil)
	if err != nil {
		return nil, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("cdp /json/list status %d", resp.StatusCode)
	}
	var tabs []Tab
	if err := json.NewDecoder(resp.Body).Decode(&tabs); err != nil {
		return nil, err
	}
	var pages []Tab
	for _, t := range tabs {
		if t.Type == "page" || t.Type == "" {
			pages = append(pages, t)
		}
	}
	return pages, nil
}

func fetchDebugTargets(ctx context.Context, client HTTPDoer, endpoint string) ([]Tab, error) {
	endpoint = strings.TrimRight(strings.TrimSpace(endpoint), "/")
	if !strings.HasPrefix(endpoint, "http://") && !strings.HasPrefix(endpoint, "https://") {
		endpoint = "http://" + endpoint
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint+"/json/list", nil)
	if err != nil {
		return nil, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("cdp /json/list status %d", resp.StatusCode)
	}
	var tabs []Tab
	if err := json.NewDecoder(resp.Body).Decode(&tabs); err != nil {
		return nil, err
	}
	return tabs, nil
}

func mergeOpenerIDs(pages []Tab, infos []targetInfo) []Tab {
	if len(pages) == 0 || len(infos) == 0 {
		return pages
	}
	byID := make(map[string]string, len(infos))
	for _, info := range infos {
		if info.TargetID != "" && info.OpenerID != "" {
			byID[info.TargetID] = info.OpenerID
		}
	}
	for i := range pages {
		if pages[i].OpenerID == "" {
			pages[i].OpenerID = byID[pages[i].ID]
		}
	}
	return pages
}

func dialCDP(ctx context.Context, wsURL string) (*cdpSession, error) {
	d := websocket.Dialer{HandshakeTimeout: 10 * time.Second}
	ws, _, err := d.DialContext(ctx, wsURL, nil)
	if err != nil {
		return nil, err
	}
	s := &cdpSession{
		ws:   ws,
		wait: make(map[int64]chan cdpResp),
	}
	go s.readLoop()
	return s, nil
}

func (s *cdpSession) readLoop() {
	for {
		_, data, err := s.ws.ReadMessage()
		if err != nil {
			s.mu.Lock()
			for id, ch := range s.wait {
				close(ch)
				delete(s.wait, id)
			}
			s.mu.Unlock()
			return
		}
		var resp cdpResp
		if err := json.Unmarshal(data, &resp); err != nil {
			continue
		}
		if resp.ID == 0 {
			if resp.Method != "" {
				s.mu.Lock()
				s.events = append(s.events, resp)
				if len(s.events) > 256 {
					s.events = s.events[len(s.events)-256:]
				}
				s.mu.Unlock()
			}
			continue
		}
		s.mu.Lock()
		ch := s.wait[resp.ID]
		if ch != nil {
			delete(s.wait, resp.ID)
			select {
			case ch <- resp:
			default:
			}
		}
		s.mu.Unlock()
	}
}

func (s *cdpSession) call(ctx context.Context, method string, params interface{}) (json.RawMessage, error) {
	return s.callSession(ctx, "", method, params)
}

func (s *cdpSession) callSession(ctx context.Context, sessionID, method string, params interface{}) (json.RawMessage, error) {
	id := atomic.AddInt64(&s.next, 1)
	msg := map[string]interface{}{
		"id":     id,
		"method": method,
	}
	if params != nil {
		msg["params"] = params
	}
	if sessionID != "" {
		msg["sessionId"] = sessionID
	}
	ch := make(chan cdpResp, 1)
	s.mu.Lock()
	s.wait[id] = ch
	err := s.ws.WriteJSON(msg)
	s.mu.Unlock()
	if err != nil {
		s.mu.Lock()
		delete(s.wait, id)
		s.mu.Unlock()
		return nil, err
	}
	timeout := 12 * time.Second
	if deadline, ok := ctx.Deadline(); ok {
		if d := time.Until(deadline); d > 0 && d < timeout {
			timeout = d
		}
	}
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		s.mu.Lock()
		delete(s.wait, id)
		s.mu.Unlock()
		return nil, ctx.Err()
	case resp, ok := <-ch:
		if !ok {
			return nil, fmt.Errorf("cdp connection closed")
		}
		if resp.Error != nil {
			return nil, fmt.Errorf("cdp %s: %s", method, resp.Error.Message)
		}
		return resp.Result, nil
	case <-timer.C:
		s.mu.Lock()
		delete(s.wait, id)
		s.mu.Unlock()
		return nil, fmt.Errorf("cdp timeout: %s", method)
	}
}

func (s *cdpSession) drainEvents() []cdpResp {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	out := s.events
	s.events = nil
	return out
}

func (s *cdpSession) close() {
	if s != nil && s.ws != nil {
		_ = s.ws.Close()
	}
}

func endpointForPort(port int) string {
	return fmt.Sprintf("http://127.0.0.1:%d", port)
}
