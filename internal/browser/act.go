package browser

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"time"
)

// ActActions is the P0 local act vocabulary (peer open_gmail/search_gmail stay peer-only).
var ActActions = []string{
	"open", "click", "click_button", "click_text", "type", "press", "eval", "wait", "set_input_files",
}

// ValidActAction reports whether action is in the P0 vocabulary.
func ValidActAction(action string) bool {
	action = strings.ToLower(strings.TrimSpace(action))
	for _, a := range ActActions {
		if a == action {
			return true
		}
	}
	return false
}

// Act performs a local CDP action using the peer vocabulary.
func (m *Manager) Act(ctx context.Context, action, target, text string, x, y int) (string, error) {
	return m.ActMode(ctx, action, target, text, "", x, y)
}

// ActMode is Act plus type mode ("insert"|"native"). Empty mode defaults to insert.
func (m *Manager) ActMode(ctx context.Context, action, target, text, mode string, x, y int) (string, error) {
	action = strings.ToLower(strings.TrimSpace(action))
	mode = strings.ToLower(strings.TrimSpace(mode))
	if action == "open_gmail" || action == "search_gmail" {
		return "", fmt.Errorf("action %q is peer-only until P2; use browser_open / browser_act on the local profile", action)
	}
	if !ValidActAction(action) {
		return "", fmt.Errorf("unknown browser action %q (open|click|click_button|click_text|type|press|eval|wait|set_input_files)", action)
	}
	if _, err := m.requireReady(ctx); err != nil {
		return "", err
	}
	m.queue.Lock()
	defer m.queue.Unlock()
	if _, err := m.listAndNote(ctx, tabFromContext(ctx)); err != nil {
		return "", err
	}

	var out string
	var err error
	switch action {
	case "open":
		u := target
		if u == "" {
			u = text
		}
		if err := CheckAllowedOrigin(u, m.Config.AllowedOrigins); err != nil {
			return "", err
		}
		parsed, err := NormalizeURL(u)
		if err != nil {
			return "", err
		}
		if err := m.navigate(ctx, parsed.String()); err != nil {
			return "", err
		}
		m.setLastURL(parsed.String())
		out = "opened " + parsed.String()
	case "wait":
		out, err = m.waitFor(ctx, target, text, x)
	case "set_input_files":
		paths := splitFilePaths(text)
		if len(paths) == 0 {
			paths = splitFilePaths(target)
			target = ""
		}
		if len(paths) == 0 {
			return "", fmt.Errorf("set_input_files needs text=absolute workspace path(s)")
		}
		if err := m.setInputFiles(ctx, strings.TrimSpace(target), paths); err != nil {
			return "", err
		}
		out = fmt.Sprintf("set_input_files ok files=%v selector=%q", paths, target)
	case "click_text", "click_button":
		needle := text
		if needle == "" {
			needle = target
		}
		if strings.TrimSpace(needle) == "" {
			return "", fmt.Errorf("%s needs text=substring (button label)", action)
		}
		var hit string
		err = m.withPage(ctx, func(s *cdpSession) error {
			var e error
			hit, e = cdpClickText(ctx, s, needle, action == "click_button")
			return e
		})
		if err != nil {
			return "", err
		}
		out = action + " hit=" + hit
	case "click":
		err = m.withPage(ctx, func(s *cdpSession) error {
			_, _ = s.call(ctx, "Runtime.enable", nil)
			if strings.TrimSpace(target) != "" {
				if !strings.ContainsAny(target, ".#[]>:=()") && !strings.HasPrefix(target, "text=") {
					_, e := cdpClickText(ctx, s, target, false)
					return e
				}
				if strings.HasPrefix(target, "text=") {
					_, e := cdpClickText(ctx, s, strings.TrimPrefix(target, "text="), false)
					return e
				}
				if err := validateCSSSelector(target); err != nil {
					return err
				}
				expr := fmt.Sprintf(`(function(){
  try {
    const el = document.querySelector(%q);
    if (!el) return JSON.stringify({ok:false, reason:'not_found'});
    el.scrollIntoView({block:'center', inline:'center'});
    el.click();
    return JSON.stringify({ok:true});
  } catch (e) {
    return JSON.stringify({ok:false, reason:String(e && e.message ? e.message : e)});
  }
})()`, target)
				raw, err := s.call(ctx, "Runtime.evaluate", map[string]interface{}{
					"expression":    expr,
					"returnByValue": true,
				})
				if err != nil {
					return err
				}
				var res struct {
					Result struct {
						Value string `json:"value"`
					} `json:"result"`
				}
				_ = json.Unmarshal(raw, &res)
				var parsed struct {
					OK     bool   `json:"ok"`
					Reason string `json:"reason"`
				}
				if err := json.Unmarshal([]byte(res.Result.Value), &parsed); err != nil || res.Result.Value == "" {
					return fmt.Errorf("CSS click failed for %q — use click_text/click_button or a valid CSS selector", target)
				}
				if !parsed.OK {
					if parsed.Reason == "not_found" {
						return fmt.Errorf("selector not found: %s", target)
					}
					return fmt.Errorf("CSS click failed for %q: %s", target, parsed.Reason)
				}
				return nil
			}
			if x == 0 && y == 0 {
				return fmt.Errorf("click needs target selector, click_text, click_button, or x,y")
			}
			return cdpClick(ctx, s, float64(x), float64(y))
		})
		if err != nil {
			return "", err
		}
		out = "click ok"
	case "type":
		err = m.withPage(ctx, func(s *cdpSession) error {
			_, _ = s.call(ctx, "Runtime.enable", nil)
			if strings.TrimSpace(target) != "" {
				expr := fmt.Sprintf(`(function(){
  const el = document.querySelector(%q);
  if (!el) return 'not_found';
  el.focus();
  return 'ok';
})()`, target)
				raw, err := s.call(ctx, "Runtime.evaluate", map[string]interface{}{
					"expression":    expr,
					"returnByValue": true,
				})
				if err != nil {
					return err
				}
				var res struct {
					Result struct {
						Value string `json:"value"`
					} `json:"result"`
				}
				_ = json.Unmarshal(raw, &res)
				if res.Result.Value == "not_found" {
					return fmt.Errorf("selector not found: %s", target)
				}
			}
			if mode == "native" {
				return cdpNativeType(ctx, s, text)
			}
			if mode != "" && mode != "insert" {
				return fmt.Errorf("type mode must be insert|native")
			}
			_, err := s.call(ctx, "Input.insertText", map[string]interface{}{"text": text})
			return err
		})
		if err != nil {
			return "", err
		}
		out = "typed"
	case "press":
		key := text
		if key == "" {
			key = target
		}
		if strings.TrimSpace(key) == "" {
			return "", fmt.Errorf("press needs text=key")
		}
		err = m.withPage(ctx, func(s *cdpSession) error {
			keyName, code := normalizeKey(key)
			_, err := s.call(ctx, "Input.dispatchKeyEvent", map[string]interface{}{
				"type": "keyDown", "key": keyName, "code": code,
			})
			if err != nil {
				return err
			}
			_, err = s.call(ctx, "Input.dispatchKeyEvent", map[string]interface{}{
				"type": "keyUp", "key": keyName, "code": code,
			})
			return err
		})
		if err != nil {
			return "", err
		}
		out = "pressed " + key
	case "eval":
		expr := text
		if expr == "" {
			expr = target
		}
		if EvalLeaksSecrets(expr) {
			return "", fmt.Errorf("eval cannot return document.cookie, Network.getCookies, or storage dumps")
		}
		err = m.withPage(ctx, func(s *cdpSession) error {
			raw, err := s.call(ctx, "Runtime.evaluate", map[string]interface{}{
				"expression":    expr,
				"returnByValue": true,
			})
			if err != nil {
				return err
			}
			out = string(raw)
			if len(out) > 4000 {
				out = out[:4000] + "…"
			}
			return nil
		})
		if err != nil {
			return "", err
		}
	}
	return ScrubResult(out), err
}

func (m *Manager) waitFor(ctx context.Context, selector, needle string, timeoutMS int) (string, error) {
	if timeoutMS <= 0 {
		timeoutMS = 10000
	}
	if timeoutMS > 60000 {
		timeoutMS = 60000
	}
	selector = strings.TrimSpace(selector)
	needle = strings.TrimSpace(needle)
	if selector == "" && needle == "" {
		d := time.Duration(timeoutMS) * time.Millisecond
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(d):
			return fmt.Sprintf("wait slept %dms", timeoutMS), nil
		}
	}
	deadline := time.Now().Add(time.Duration(timeoutMS) * time.Millisecond)
	poll := 250 * time.Millisecond
	var detail string
	for {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		found, d, err := m.pollCondition(ctx, selector, needle)
		detail = d
		if err == nil && found {
			return ScrubResult("wait ok " + detail), nil
		}
		if time.Now().After(deadline) {
			why := "timeout"
			if err != nil {
				why = err.Error()
			}
			return "", fmt.Errorf("wait timeout after %dms (selector=%q text=%q last=%s): %s",
				timeoutMS, selector, needle, why, detail)
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(poll):
		}
	}
}

func (m *Manager) pollCondition(ctx context.Context, selector, needle string) (bool, string, error) {
	var detail string
	var found bool
	err := m.withPage(ctx, func(s *cdpSession) error {
		_, _ = s.call(ctx, "Runtime.enable", nil)
		expr := fmt.Sprintf(`(function(){
  const sel = %q;
  const needle = %q;
  let selOk = true;
  let textOk = true;
  let info = {};
  if (sel) {
    const el = document.querySelector(sel);
    selOk = !!el;
    info.selector_found = selOk;
  }
  if (needle) {
    const body = (document.body && (document.body.innerText || document.body.textContent) || '');
    textOk = body.toLowerCase().indexOf(needle.toLowerCase()) >= 0;
    info.text_found = textOk;
    info.url = location.href;
    info.title = document.title;
  } else {
    info.url = location.href;
    info.title = document.title;
  }
  info.ok = selOk && textOk;
  return JSON.stringify(info);
})()`, selector, needle)
		raw, err := s.call(ctx, "Runtime.evaluate", map[string]interface{}{
			"expression":    expr,
			"returnByValue": true,
		})
		if err != nil {
			return err
		}
		var res struct {
			Result struct {
				Value string `json:"value"`
			} `json:"result"`
		}
		_ = json.Unmarshal(raw, &res)
		detail = res.Result.Value
		var info struct {
			OK bool `json:"ok"`
		}
		if json.Unmarshal([]byte(detail), &info) == nil {
			found = info.OK
		}
		return nil
	})
	return found, detail, err
}

func (m *Manager) setInputFiles(ctx context.Context, selector string, paths []string) error {
	for _, p := range paths {
		if _, err := os.Stat(p); err != nil {
			return fmt.Errorf("file not found: %s (%v)", p, err)
		}
	}
	return m.withPage(ctx, func(s *cdpSession) error {
		_, _ = s.call(ctx, "DOM.enable", nil)
		_, _ = s.call(ctx, "Runtime.enable", nil)
		selExpr := `document.querySelector('input[type=file]')`
		if strings.TrimSpace(selector) != "" {
			selExpr = fmt.Sprintf("document.querySelector(%q)", selector)
		}
		raw, err := s.call(ctx, "Runtime.evaluate", map[string]interface{}{
			"expression":    selExpr,
			"returnByValue": false,
			"objectGroup":   "marble-file",
		})
		if err != nil {
			return err
		}
		var res struct {
			Result struct {
				ObjectID string `json:"objectId"`
				Type     string `json:"type"`
				Subtype  string `json:"subtype"`
			} `json:"result"`
		}
		if err := json.Unmarshal(raw, &res); err != nil {
			return fmt.Errorf("parse file input object: %w", err)
		}
		if res.Result.ObjectID == "" || res.Result.Type == "undefined" || res.Result.Subtype == "null" {
			return fmt.Errorf("no file input found (selector=%q)", selector)
		}
		_, err = s.call(ctx, "DOM.setFileInputFiles", map[string]interface{}{
			"objectId": res.Result.ObjectID,
			"files":    paths,
		})
		return err
	})
}

func splitFilePaths(s string) []string {
	s = strings.TrimSpace(s)
	if s == "" {
		return nil
	}
	parts := strings.FieldsFunc(s, func(r rune) bool {
		return r == ',' || r == '\n' || r == ';'
	})
	var out []string
	for _, p := range parts {
		p = strings.TrimSpace(p)
		p = strings.Trim(p, `"'`)
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}

func validateCSSSelector(sel string) error {
	low := strings.ToLower(sel)
	if strings.Contains(low, ":contains") || strings.Contains(low, ":has(") ||
		strings.Contains(low, ":eq(") || strings.Contains(sel, "$(") {
		return fmt.Errorf("invalid CSS selector %q — jQuery pseudos are not supported; use action=click_button", sel)
	}
	return nil
}

// cdpNativeType dispatches rawKeyDown+char per rune so Chrome form heuristics fire.
func cdpNativeType(ctx context.Context, s *cdpSession, text string) error {
	for _, r := range text {
		ch := string(r)
		if _, err := s.call(ctx, "Input.dispatchKeyEvent", map[string]interface{}{
			"type": "rawKeyDown", "key": ch, "text": ch, "unmodifiedText": ch,
		}); err != nil {
			return err
		}
		if _, err := s.call(ctx, "Input.dispatchKeyEvent", map[string]interface{}{
			"type": "char", "key": ch, "text": ch, "unmodifiedText": ch,
		}); err != nil {
			return err
		}
	}
	return nil
}

func cdpClick(ctx context.Context, s *cdpSession, x, y float64) error {
	for _, typ := range []string{"mousePressed", "mouseReleased"} {
		_, err := s.call(ctx, "Input.dispatchMouseEvent", map[string]interface{}{
			"type": typ, "x": x, "y": y, "button": "left", "clickCount": 1,
		})
		if err != nil {
			return err
		}
	}
	return nil
}

func cdpClickText(ctx context.Context, s *cdpSession, needle string, buttonsOnly bool) (string, error) {
	_, _ = s.call(ctx, "Runtime.enable", nil)
	b, _ := json.Marshal(needle)
	mode, _ := json.Marshal(map[string]bool{"buttons_only": buttonsOnly})
	expr := fmt.Sprintf(`(function(){
  const needle = %s.toLowerCase().trim();
  const mode = %s;
  if (!needle) return JSON.stringify({ok:false, reason:'empty'});
  const candidates = [];
  function labelOf(el) {
    return ((el.getAttribute('aria-label')||'') + ' ' + (el.innerText||el.value||'')).replace(/\s+/g,' ').trim();
  }
  document.querySelectorAll('button, [role="button"], input[type="submit"], input[type="button"], a').forEach(el => {
    const label = labelOf(el);
    if (!label) return;
    const low = label.toLowerCase();
    const idx = low.indexOf(needle);
    if (idx < 0) return;
    let score = label.length + idx;
    if (low === needle) score -= 1000;
    candidates.push({el, label, score});
  });
  if (!mode.buttons_only) {
    document.querySelectorAll('tr.zA, div[role="row"], div[role="option"], div[role="link"]').forEach(el => {
      const label = labelOf(el);
      if (!label) return;
      const idx = label.toLowerCase().indexOf(needle);
      if (idx < 0) return;
      candidates.push({el, label: label.slice(0,160), score: Math.min(label.length, 200) + idx - 500});
    });
  }
  if (!candidates.length) {
    return JSON.stringify({ok:false, reason:'not_found', needle:needle});
  }
  candidates.sort((a,b) => a.score - b.score);
  if (candidates.length >= 2) {
    const a = candidates[0], b = candidates[1];
    if (Math.abs(a.score - b.score) < 40 && a.label.toLowerCase() !== b.label.toLowerCase()) {
      return JSON.stringify({ok:false, reason:'ambiguous', candidates: candidates.slice(0,5).map(c => c.label.slice(0,80))});
    }
  }
  const best = candidates[0].el;
  best.scrollIntoView({block:'center', inline:'center'});
  best.click();
  return JSON.stringify({ok:true, preview:(best.innerText||best.value||'').replace(/\s+/g,' ').trim().slice(0,160)});
})()`, string(b), string(mode))
	raw, err := s.call(ctx, "Runtime.evaluate", map[string]interface{}{
		"expression":    expr,
		"returnByValue": true,
	})
	if err != nil {
		return "", err
	}
	var res struct {
		Result struct {
			Value string `json:"value"`
		} `json:"result"`
	}
	_ = json.Unmarshal(raw, &res)
	if res.Result.Value == "" {
		return "", fmt.Errorf("no visible element containing %q", needle)
	}
	var parsed struct {
		OK         bool     `json:"ok"`
		Reason     string   `json:"reason"`
		Candidates []string `json:"candidates"`
	}
	if err := json.Unmarshal([]byte(res.Result.Value), &parsed); err != nil {
		return "", fmt.Errorf("click_text parse failed for %q", needle)
	}
	if !parsed.OK {
		if parsed.Reason == "ambiguous" {
			return "", fmt.Errorf("ambiguous label %q — candidates: %s", needle, strings.Join(parsed.Candidates, " | "))
		}
		kind := "element"
		if buttonsOnly {
			kind = "button"
		}
		return "", fmt.Errorf("not_found: no visible %s containing %q", kind, needle)
	}
	return res.Result.Value, nil
}

func normalizeKey(key string) (name, code string) {
	k := strings.TrimSpace(key)
	switch strings.ToLower(k) {
	case "enter", "return":
		return "Enter", "Enter"
	case "tab":
		return "Tab", "Tab"
	case "escape", "esc":
		return "Escape", "Escape"
	case "backspace":
		return "Backspace", "Backspace"
	default:
		if len(k) == 1 {
			return k, "Key" + strings.ToUpper(k)
		}
		return k, k
	}
}
