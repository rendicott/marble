package browser

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

// PaymentFillRequest is the in-process fill plan input (secrets stay here).
type PaymentFillRequest struct {
	ProfileID   string
	HolderName  string
	Email       string
	Phone       string
	Address     map[string]string
	Expiry      string
	Brand       string
	Last4       string
	PAN         string
	CVV         string
	Target      string
	Fields      map[string]string
	Allowlist   []string
	ContactOnly bool
}

// PaymentFillFieldResult is one filled field — never a secret value.
type PaymentFillFieldResult struct {
	FieldKind   string `json:"field_kind"`
	FrameOrigin string `json:"frame_origin"`
	Filled      bool   `json:"filled"`
}

// PaymentFillResult is the tool-facing fill result.
type PaymentFillResult struct {
	Profile   string                   `json:"profile"`
	CardBrand string                   `json:"card_brand,omitempty"`
	CardLast4 string                   `json:"card_last4,omitempty"`
	TopOrigin string                   `json:"top_origin,omitempty"`
	Fields    []PaymentFillFieldResult `json:"fields"`
}

type plannedFill struct {
	DetectedField
	Value     string
	SessionID string
	ContextID int64
	IFrameWS  string
}

// PaymentFillPlan is computed before confirm; values never leave the process.
type PaymentFillPlan struct {
	ProfileID       string
	Brand           string
	Last4           string
	TopOrigin       string
	TopHost         string
	Fills           []plannedFill
	NeedsConfirm    bool
	SecretFields    int
	CardFieldsFound int
}

// PlanPaymentFill walks frames, detects fields, and applies origin gates.
// It does not type. Call ExecutePaymentFill after operator confirm when needed.
func (m *Manager) PlanPaymentFill(ctx context.Context, sessionProfile string, req PaymentFillRequest) (PaymentFillPlan, error) {
	var zero PaymentFillPlan
	if _, err := m.requireReady(ctx); err != nil {
		return zero, err
	}
	_ = sessionProfile
	m.queue.Lock()
	defer m.queue.Unlock()
	if _, err := m.listAndNote(ctx, tabFromContext(ctx)); err != nil {
		return zero, err
	}
	var plan PaymentFillPlan
	err := m.withPage(ctx, func(s *cdpSession) error {
		p, err := planPaymentFillSession(ctx, s, req)
		plan = p
		return err
	})
	if err != nil {
		return plan, err
	}
	if err := m.mergeIFramePaymentPlan(ctx, req, &plan); err != nil {
		return PaymentFillPlan{}, err
	}
	return plan, nil
}

// ExecutePaymentFill types a previously gated plan with native key events.
func (m *Manager) ExecutePaymentFill(ctx context.Context, plan PaymentFillPlan) (PaymentFillResult, error) {
	var zero PaymentFillResult
	if _, err := m.requireReady(ctx); err != nil {
		return zero, err
	}
	m.queue.Lock()
	defer m.queue.Unlock()
	if _, err := m.listAndNote(ctx, tabFromContext(ctx)); err != nil {
		return zero, err
	}
	var out PaymentFillResult
	err := m.withPage(ctx, func(s *cdpSession) error {
		res, err := executePaymentFillSession(ctx, m, s, plan)
		out = res
		return err
	})
	plan.wipe()
	return out, err
}

// Wipe clears in-process secret values from a fill plan.
func (p *PaymentFillPlan) Wipe() {
	p.wipe()
}

func (p *PaymentFillPlan) wipe() {
	if p == nil {
		return
	}
	for i := range p.Fills {
		p.Fills[i].Value = ""
	}
}

func planPaymentFillSession(ctx context.Context, s *cdpSession, req PaymentFillRequest) (PaymentFillPlan, error) {
	var zero PaymentFillPlan
	_, _ = s.call(ctx, "Page.enable", nil)
	_, _ = s.call(ctx, "Runtime.enable", nil)
	_ = attachPaymentFrames(ctx, s)

	tree, topOrigin, err := readFrameTree(ctx, s)
	if err != nil {
		return zero, err
	}
	frames := WalkFrames(tree)
	sessions := iframeSessions(s)

	var hints []FieldHint
	frameExecs := map[string]frameExec{}
	for _, fr := range frames {
		origin := fr.Origin
		if origin == "" {
			origin = originFromURL(fr.URL)
		}
		ex := frameExec{FrameID: fr.ID, Origin: origin, URL: fr.URL}
		if sid := sessions[fr.ID]; sid != "" {
			ex.SessionID = sid
			_, _ = s.callSession(ctx, sid, "Runtime.enable", nil)
		}
		scan, err := scanFrameFields(ctx, s, ex)
		if err != nil {
			continue
		}
		if scan.Origin != "" {
			ex.Origin = scan.Origin
			origin = scan.Origin
		}
		ex.ContextID = scan.ContextID
		frameExecs[fr.ID] = ex
		for _, h := range scan.Fields {
			h.FrameID = fr.ID
			h.FrameOrigin = origin
			h.FrameURL = fr.URL
			hints = append(hints, h)
		}
		if req.Target != "" && (fr.ID == tree.ID || SameSite(origin, topOrigin)) {
			// selector may live in this frame; recorded if scan finds it
			_ = scan.Active
		}
	}

	detected := DetectPaymentFields(hints)
	if req.Target != "" {
		detected = filterTarget(detected, hints, req.Target)
	}

	want := wantedKinds(req)
	allow := req.Allowlist
	if len(allow) == 0 {
		allow = DefaultPaymentAllowlist()
	}

	var fills []plannedFill
	cardFound := 0
	for _, d := range detected {
		if !want[d.Kind] && !want[aliasKind(d.Kind)] {
			continue
		}
		if IsCardFieldKind(d.Kind) {
			cardFound++
			host := OriginHost(d.FrameOrigin)
			if !HostOnPaymentAllowlist(host, allow) {
				return zero, fmt.Errorf("card field %s is in non-allowlisted frame origin %s", d.Kind, d.FrameOrigin)
			}
		}
		if IsContactFieldKind(d.Kind) {
			if !SameSite(d.FrameOrigin, topOrigin) {
				return zero, fmt.Errorf("contact field %s refused: frame origin %s differs from top site %s", d.Kind, d.FrameOrigin, topOrigin)
			}
		}
		val := valueForKind(req, d.Kind)
		if val == "" {
			continue
		}
		ex := frameExecs[d.FrameID]
		fills = append(fills, plannedFill{DetectedField: d, Value: val, SessionID: ex.SessionID, ContextID: ex.ContextID})
	}

	needCard := wantsCardSecrets(req)
	if needCard && strings.TrimSpace(req.PAN) == "" && wantsKind(req, "card_number") {
		return zero, fmt.Errorf("profile has no vaulted PAN")
	}

	secretN := 0
	for _, f := range fills {
		if IsPaymentSecretKind(f.Kind) {
			secretN++
		}
	}
	return PaymentFillPlan{
		ProfileID:       req.ProfileID,
		Brand:           req.Brand,
		Last4:           req.Last4,
		TopOrigin:       topOrigin,
		TopHost:         OriginHost(topOrigin),
		Fills:           fills,
		NeedsConfirm:    secretN > 0,
		SecretFields:    secretN,
		CardFieldsFound: cardFound,
	}, nil
}

func executePaymentFillSession(ctx context.Context, m *Manager, s *cdpSession, plan PaymentFillPlan) (PaymentFillResult, error) {
	out := PaymentFillResult{
		Profile:   plan.ProfileID,
		CardBrand: plan.Brand,
		CardLast4: plan.Last4,
		TopOrigin: plan.TopOrigin,
		Fields:    []PaymentFillFieldResult{},
	}
	for _, f := range plan.Fills {
		sess := s
		closeSess := false
		if f.IFrameWS != "" && m != nil {
			ifs, err := m.dial(ctx, f.IFrameWS)
			if err != nil {
				return out, err
			}
			sess = ifs
			closeSess = true
			f.SessionID = ""
		}
		err := focusFrameField(ctx, sess, f)
		if err == nil {
			err = nativeTypeSession(ctx, sess, f.SessionID, f.Value)
		}
		if closeSess {
			sess.close()
		}
		if err != nil {
			return out, err
		}
		out.Fields = append(out.Fields, PaymentFillFieldResult{
			FieldKind: f.Kind, FrameOrigin: f.FrameOrigin, Filled: true,
		})
	}
	return out, nil
}

func (m *Manager) mergeIFramePaymentPlan(ctx context.Context, req PaymentFillRequest, plan *PaymentFillPlan) error {
	if m == nil || plan == nil {
		return nil
	}
	m.mu.Lock()
	ep := m.endpoint
	client := m.HTTP
	m.mu.Unlock()
	if ep == "" || client == nil {
		return nil
	}
	targets, err := fetchDebugTargets(ctx, client, ep)
	if err != nil {
		return nil
	}
	allow := req.Allowlist
	if len(allow) == 0 {
		allow = DefaultPaymentAllowlist()
	}
	want := wantedKinds(req)
	seenSel := map[string]bool{}
	for _, f := range plan.Fills {
		seenSel[f.FrameID+"|"+f.Selector+"|"+f.Kind] = true
	}
	for _, t := range targets {
		if t.Type != "iframe" && t.Type != "webview" {
			continue
		}
		if t.WSURL == "" {
			continue
		}
		origin := originFromURL(t.URL)
		ifs, err := m.dial(ctx, t.WSURL)
		if err != nil {
			continue
		}
		_, _ = ifs.call(ctx, "Runtime.enable", nil)
		scan, err := scanFrameFields(ctx, ifs, frameExec{Origin: origin, URL: t.URL})
		ifs.close()
		if err != nil {
			continue
		}
		if scan.Origin != "" {
			origin = scan.Origin
		}
		var hints []FieldHint
		for _, h := range scan.Fields {
			h.FrameID = t.ID
			h.FrameOrigin = origin
			h.FrameURL = t.URL
			hints = append(hints, h)
		}
		detected := DetectPaymentFields(hints)
		if req.Target != "" {
			detected = filterTarget(detected, hints, req.Target)
		}
		for _, d := range detected {
			if !want[d.Kind] && !want[aliasKind(d.Kind)] {
				continue
			}
			if IsCardFieldKind(d.Kind) {
				plan.CardFieldsFound++
				host := OriginHost(d.FrameOrigin)
				if !HostOnPaymentAllowlist(host, allow) {
					plan.wipe()
					return fmt.Errorf("card field %s is in non-allowlisted frame origin %s", d.Kind, d.FrameOrigin)
				}
			}
			if IsContactFieldKind(d.Kind) && !SameSite(d.FrameOrigin, plan.TopOrigin) {
				plan.wipe()
				return fmt.Errorf("contact field %s refused: frame origin %s differs from top site %s", d.Kind, d.FrameOrigin, plan.TopOrigin)
			}
			val := valueForKind(req, d.Kind)
			if val == "" {
				continue
			}
			key := d.FrameID + "|" + d.Selector + "|" + d.Kind
			if seenSel[key] {
				continue
			}
			seenSel[key] = true
			plan.Fills = append(plan.Fills, plannedFill{DetectedField: d, Value: val, IFrameWS: t.WSURL})
			if IsPaymentSecretKind(d.Kind) {
				plan.SecretFields++
				plan.NeedsConfirm = true
			}
		}
	}
	if wantsCardSecrets(req) && plan.CardFieldsFound == 0 {
		return fmt.Errorf("no card fields found anywhere")
	}
	return nil
}

type frameExec struct {
	FrameID   string
	Origin    string
	URL       string
	SessionID string
	ContextID int64
}

type frameScan struct {
	Fields    []FieldHint
	Active    string
	Origin    string
	ContextID int64
}

func originFromURL(raw string) string {
	h := OriginHost(raw)
	if h == "" {
		return ""
	}
	if strings.HasPrefix(strings.ToLower(raw), "http://") {
		return "http://" + h
	}
	return "https://" + h
}

func readFrameTree(ctx context.Context, s *cdpSession) (FrameNode, string, error) {
	raw, err := s.call(ctx, "Page.getFrameTree", nil)
	if err != nil {
		return FrameNode{}, "", err
	}
	var wrap struct {
		FrameTree cdpFrameTree `json:"frameTree"`
	}
	if err := json.Unmarshal(raw, &wrap); err != nil {
		return FrameNode{}, "", err
	}
	node := convertFrameTree(wrap.FrameTree)
	origin := node.Origin
	if origin == "" {
		origin = originFromURL(node.URL)
	}
	return node, origin, nil
}

type cdpFrameTree struct {
	Frame struct {
		ID             string `json:"id"`
		URL            string `json:"url"`
		SecurityOrigin string `json:"securityOrigin"`
	} `json:"frame"`
	ChildFrames []cdpFrameTree `json:"childFrames"`
}

func convertFrameTree(t cdpFrameTree) FrameNode {
	n := FrameNode{ID: t.Frame.ID, URL: t.Frame.URL, Origin: t.Frame.SecurityOrigin}
	for _, c := range t.ChildFrames {
		n.Children = append(n.Children, convertFrameTree(c))
	}
	return n
}

func attachPaymentFrames(ctx context.Context, s *cdpSession) error {
	_, err := s.call(ctx, "Target.setAutoAttach", map[string]interface{}{
		"autoAttach":             true,
		"waitForDebuggerOnStart": false,
		"flatten":                true,
	})
	time.Sleep(50 * time.Millisecond)
	return err
}

func iframeSessions(s *cdpSession) map[string]string {
	out := map[string]string{}
	for _, ev := range s.drainEvents() {
		if ev.Method != "Target.attachedToTarget" {
			continue
		}
		var p struct {
			SessionID  string `json:"sessionId"`
			TargetInfo struct {
				TargetID string `json:"targetId"`
				Type     string `json:"type"`
				URL      string `json:"url"`
			} `json:"targetInfo"`
		}
		_ = json.Unmarshal(ev.Params, &p)
		if p.SessionID == "" {
			continue
		}
		if p.TargetInfo.TargetID != "" {
			out[p.TargetInfo.TargetID] = p.SessionID
		}
	}
	return out
}

func scanFrameFields(ctx context.Context, s *cdpSession, ex frameExec) (frameScan, error) {
	var zero frameScan
	contextID := int64(0)
	if ex.SessionID == "" && ex.FrameID != "" {
		raw, err := s.call(ctx, "Page.createIsolatedWorld", map[string]interface{}{
			"frameId":              ex.FrameID,
			"worldName":            "marble-payment",
			"grantUniversalAccess": false,
		})
		if err == nil {
			var w struct {
				ExecutionContextID int64 `json:"executionContextId"`
			}
			_ = json.Unmarshal(raw, &w)
			contextID = w.ExecutionContextID
		}
	}
	params := map[string]interface{}{
		"expression":    paymentScanJS,
		"returnByValue": true,
	}
	if contextID != 0 {
		params["contextId"] = contextID
	}
	var raw json.RawMessage
	var err error
	if ex.SessionID != "" {
		raw, err = s.callSession(ctx, ex.SessionID, "Runtime.evaluate", params)
	} else {
		raw, err = s.call(ctx, "Runtime.evaluate", params)
	}
	if err != nil {
		return zero, err
	}
	var res struct {
		Result struct {
			Value string `json:"value"`
		} `json:"result"`
	}
	_ = json.Unmarshal(raw, &res)
	var payload struct {
		Fields []FieldHint `json:"fields"`
		Active string      `json:"active"`
		Origin string      `json:"origin"`
	}
	if err := json.Unmarshal([]byte(res.Result.Value), &payload); err != nil {
		return zero, err
	}
	return frameScan{Fields: payload.Fields, Active: payload.Active, Origin: payload.Origin, ContextID: contextID}, nil
}

func filterTarget(detected []DetectedField, hints []FieldHint, target string) []DetectedField {
	target = strings.TrimSpace(target)
	if target == "" {
		return detected
	}
	var matched []DetectedField
	for _, d := range detected {
		if d.Selector == target {
			matched = append(matched, d)
		}
	}
	if len(matched) > 0 {
		return matched
	}
	for _, h := range hints {
		if h.Selector == target || "#"+h.ID == target {
			kind := ClassifyPaymentField(h)
			if kind == "" {
				kind = "card_number"
			}
			return []DetectedField{{Kind: kind, Selector: target, FrameID: h.FrameID, FrameOrigin: h.FrameOrigin}}
		}
	}
	return detected
}

func wantedKinds(req PaymentFillRequest) map[string]bool {
	want := map[string]bool{}
	if len(req.Fields) == 0 {
		if req.ContactOnly {
			for _, k := range []string{"name", "holder_name", "given-name", "family-name", "email", "phone", "address-line1", "address-line2", "address-level1", "address-level2", "postal-code", "country", "street-address"} {
				want[k] = true
			}
			return want
		}
		for _, k := range []string{"card_number", "cvv", "expiry", "cc-exp-month", "cc-exp-year", "cc_name",
			"name", "holder_name", "given-name", "family-name", "email", "phone",
			"address-line1", "address-line2", "address-level1", "address-level2", "postal-code", "country", "street-address"} {
			want[k] = true
		}
		return want
	}
	for k, v := range req.Fields {
		k = strings.ToLower(strings.TrimSpace(k))
		if strings.TrimSpace(v) == "" || strings.EqualFold(v, "auto") || v == "true" {
			want[aliasKind(k)] = true
			want[k] = true
		}
	}
	return want
}

func aliasKind(k string) string {
	switch strings.ToLower(k) {
	case "pan", "cc-number", "cardnumber":
		return "card_number"
	case "cvc", "cc-csc", "cc-cvv":
		return "cvv"
	case "cc-exp":
		return "expiry"
	case "cc-name":
		return "cc_name"
	default:
		return k
	}
}

func wantsKind(req PaymentFillRequest, kind string) bool {
	return wantedKinds(req)[kind] || wantedKinds(req)[aliasKind(kind)]
}

func wantsCardSecrets(req PaymentFillRequest) bool {
	if req.ContactOnly {
		return false
	}
	w := wantedKinds(req)
	return w["card_number"] || w["cvv"] || w["pan"]
}

func valueForKind(req PaymentFillRequest, kind string) string {
	switch kind {
	case "card_number":
		return req.PAN
	case "cvv":
		return req.CVV
	case "expiry":
		return req.Expiry
	case "cc-exp-month":
		m, _ := splitExpiry(req.Expiry)
		return m
	case "cc-exp-year":
		_, y := splitExpiry(req.Expiry)
		return y
	case "cc_name", "name", "holder_name":
		return req.HolderName
	case "given-name":
		return firstToken(req.HolderName)
	case "family-name":
		return lastToken(req.HolderName)
	case "email":
		return req.Email
	case "phone":
		return req.Phone
	case "address-line1", "street-address", "address":
		return req.Address["line1"]
	case "address-line2":
		return req.Address["line2"]
	case "address-level2":
		return req.Address["city"]
	case "address-level1":
		return req.Address["region"]
	case "postal-code":
		return req.Address["postal"]
	case "country":
		return req.Address["country"]
	}
	return ""
}

func splitExpiry(exp string) (month, year string) {
	exp = strings.TrimSpace(exp)
	exp = strings.ReplaceAll(exp, " ", "")
	parts := strings.FieldsFunc(exp, func(r rune) bool { return r == '/' || r == '-' })
	if len(parts) >= 1 {
		month = parts[0]
	}
	if len(parts) >= 2 {
		year = parts[1]
	}
	return month, year
}

func firstToken(s string) string {
	f := strings.Fields(s)
	if len(f) == 0 {
		return ""
	}
	return f[0]
}

func lastToken(s string) string {
	f := strings.Fields(s)
	if len(f) == 0 {
		return ""
	}
	return f[len(f)-1]
}

func focusFrameField(ctx context.Context, s *cdpSession, f plannedFill) error {
	sel := f.Selector
	if sel == "" {
		return fmt.Errorf("no selector for %s", f.Kind)
	}
	if err := validateCSSSelector(sel); err != nil {
		return err
	}
	expr := fmt.Sprintf(`(function(){
  const el = document.querySelector(%q);
  if (!el) return 'not_found';
  el.focus();
  if (el.select) el.select();
  return 'ok';
})()`, sel)
	params := map[string]interface{}{"expression": expr, "returnByValue": true}
	if f.ContextID != 0 {
		params["contextId"] = f.ContextID
	}
	var raw json.RawMessage
	var err error
	if f.SessionID != "" {
		raw, err = s.callSession(ctx, f.SessionID, "Runtime.evaluate", params)
	} else {
		raw, err = s.call(ctx, "Runtime.evaluate", params)
	}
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
		return fmt.Errorf("selector not found: %s", sel)
	}
	return nil
}

func nativeTypeSession(ctx context.Context, s *cdpSession, sessionID, text string) error {
	for _, r := range text {
		ch := string(r)
		down := map[string]interface{}{"type": "rawKeyDown", "key": ch, "text": ch, "unmodifiedText": ch}
		char := map[string]interface{}{"type": "char", "key": ch, "text": ch, "unmodifiedText": ch}
		if sessionID != "" {
			if _, err := s.callSession(ctx, sessionID, "Input.dispatchKeyEvent", down); err != nil {
				return err
			}
			if _, err := s.callSession(ctx, sessionID, "Input.dispatchKeyEvent", char); err != nil {
				return err
			}
			continue
		}
		if _, err := s.call(ctx, "Input.dispatchKeyEvent", down); err != nil {
			return err
		}
		if _, err := s.call(ctx, "Input.dispatchKeyEvent", char); err != nil {
			return err
		}
	}
	return nil
}

// GatePaymentFillPlan re-checks allowlist/overlay on a computed plan (tests).
func GatePaymentFillPlan(fields []DetectedField, topOrigin string, allow []string) error {
	if len(allow) == 0 {
		allow = DefaultPaymentAllowlist()
	}
	card := 0
	for _, d := range fields {
		if IsCardFieldKind(d.Kind) {
			card++
			if !HostOnPaymentAllowlist(OriginHost(d.FrameOrigin), allow) {
				return fmt.Errorf("card field %s is in non-allowlisted frame origin %s", d.Kind, d.FrameOrigin)
			}
		}
		if IsContactFieldKind(d.Kind) && !SameSite(d.FrameOrigin, topOrigin) {
			return fmt.Errorf("contact field %s refused: frame origin %s differs from top site %s", d.Kind, d.FrameOrigin, topOrigin)
		}
	}
	_ = card
	return nil
}
