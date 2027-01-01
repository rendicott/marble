package browser

import (
	"strings"
)

// FieldHint is one input discovered in a frame (tests feed these without CDP).
type FieldHint struct {
	Autocomplete string `json:"autocomplete"`
	Name         string `json:"name"`
	ID           string `json:"id"`
	Selector     string `json:"selector,omitempty"`
	FrameID      string `json:"frame_id,omitempty"`
	FrameOrigin  string `json:"frame_origin,omitempty"`
	FrameURL     string `json:"frame_url,omitempty"`
}

// DetectedField is a classified fill target.
type DetectedField struct {
	Kind        string `json:"kind"`
	Selector    string `json:"selector,omitempty"`
	FrameID     string `json:"frame_id,omitempty"`
	FrameOrigin string `json:"frame_origin,omitempty"`
}

// ClassifyPaymentField prefers autocomplete, then name/id heuristics.
func ClassifyPaymentField(h FieldHint) string {
	ac := strings.ToLower(strings.TrimSpace(h.Autocomplete))
	// autocomplete may be "section-foo billing cc-number"
	tokens := strings.Fields(ac)
	for _, tok := range tokens {
		switch tok {
		case "cc-number":
			return "card_number"
		case "cc-csc", "cc-cvv":
			return "cvv"
		case "cc-exp":
			return "expiry"
		case "cc-exp-month":
			return "cc-exp-month"
		case "cc-exp-year":
			return "cc-exp-year"
		case "cc-name":
			return "cc_name"
		case "given-name", "family-name", "additional-name", "name":
			return tok
		case "email":
			return "email"
		case "tel", "tel-national", "tel-local":
			return "phone"
		case "street-address", "address-line1", "address-line2", "address-level1", "address-level2", "postal-code", "country":
			return tok
		}
	}
	blob := strings.ToLower(h.Name + " " + h.ID + " " + h.Selector)
	blob = strings.ReplaceAll(blob, "-", "_")
	switch {
	// NB: bare "pan" removed — it matched "company"/"apartment" and made the
	// origin gate abort real checkouts (Shopify shadow-DOM proxy fields).
	// Real PAN fields carry autocomplete="cc-number" and are caught in pass 1.
	case containsAny(blob, "cardnumber", "card_number", "ccnumber", "cc_number", "pan_number", "credit_card"):
		return "card_number"
	case containsAny(blob, "cvv", "cvc", "csc", "security_code", "securitycode"):
		return "cvv"
	case containsAny(blob, "exp_month", "expmonth", "cc_exp_month"):
		return "cc-exp-month"
	case containsAny(blob, "exp_year", "expyear", "cc_exp_year"):
		return "cc-exp-year"
	case containsAny(blob, "expiry", "expiration", "cc_exp", "ccexp"):
		return "expiry"
	case containsAny(blob, "cc_name", "ccname", "cardholder", "card_name"):
		return "cc_name"
	case containsAny(blob, "first_name", "firstname", "given_name"):
		return "given-name"
	case containsAny(blob, "last_name", "lastname", "family_name"):
		return "family-name"
	case containsAny(blob, "email"):
		return "email"
	case containsAny(blob, "phone", "tel"):
		return "phone"
	case containsAny(blob, "postal", "zip"):
		return "postal-code"
	case containsAny(blob, "address_line1", "address1", "street"):
		return "address-line1"
	case containsAny(blob, "address_line2", "address2"):
		return "address-line2"
	case containsAny(blob, "city"):
		return "address-level2"
	case containsAny(blob, "state", "region", "province"):
		return "address-level1"
	case containsAny(blob, "country"):
		return "country"
	}
	return ""
}

func containsAny(blob string, needles ...string) bool {
	for _, n := range needles {
		if strings.Contains(blob, n) {
			return true
		}
	}
	return false
}

// DetectPaymentFields classifies hints; first match per kind wins.
func DetectPaymentFields(hints []FieldHint) []DetectedField {
	seen := map[string]bool{}
	out := []DetectedField{}
	// Pass 1: autocomplete-bearing hints.
	for _, h := range hints {
		if strings.TrimSpace(h.Autocomplete) == "" {
			continue
		}
		kind := ClassifyPaymentField(h)
		if kind == "" || seen[kind] {
			continue
		}
		seen[kind] = true
		out = append(out, DetectedField{Kind: kind, Selector: fieldSelector(h), FrameID: h.FrameID, FrameOrigin: h.FrameOrigin})
	}
	// Pass 2: name/id heuristics for kinds not yet found.
	for _, h := range hints {
		kind := ClassifyPaymentField(FieldHint{Name: h.Name, ID: h.ID, Selector: h.Selector})
		if kind == "" || seen[kind] {
			continue
		}
		seen[kind] = true
		origin := h.FrameOrigin
		out = append(out, DetectedField{Kind: kind, Selector: fieldSelector(h), FrameID: h.FrameID, FrameOrigin: origin})
	}
	return out
}

func fieldSelector(h FieldHint) string {
	if strings.TrimSpace(h.Selector) != "" {
		return h.Selector
	}
	if strings.TrimSpace(h.ID) != "" {
		return "#" + h.ID
	}
	if strings.TrimSpace(h.Name) != "" {
		return `[name="` + h.Name + `"]`
	}
	return ""
}

// FrameNode is a simplified Page.getFrameTree node for tests and the walker.
type FrameNode struct {
	ID       string      `json:"id"`
	URL      string      `json:"url"`
	Origin   string      `json:"origin"`
	Children []FrameNode `json:"children,omitempty"`
}

// WalkFrames flattens a frame tree (depth-first, parent first).
func WalkFrames(root FrameNode) []FrameNode {
	out := []FrameNode{root}
	for _, c := range root.Children {
		out = append(out, WalkFrames(c)...)
	}
	return out
}

const paymentScanJS = `(function(){
  function sel(el){
    if (el.id) return '#' + CSS.escape(el.id);
    if (el.name) return el.tagName.toLowerCase() + '[name="' + el.name.replace(/"/g,'') + '"]';
    return '';
  }
  var out = [];
  var nodes = document.querySelectorAll('input,select,textarea');
  for (var i = 0; i < nodes.length; i++) {
    var el = nodes[i];
    var type = (el.getAttribute('type') || '').toLowerCase();
    if (type === 'hidden' || type === 'submit' || type === 'button' || type === 'checkbox' || type === 'radio') continue;
    out.push({
      autocomplete: el.getAttribute('autocomplete') || '',
      name: el.getAttribute('name') || '',
      id: el.id || '',
      selector: sel(el)
    });
  }
  var active = document.activeElement;
  var activeSel = '';
  if (active && active !== document.body) activeSel = sel(active);
  return JSON.stringify({fields: out, active: activeSel, origin: location.origin, href: location.href});
})()`
