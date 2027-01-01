package browser

import (
	"testing"
)

func TestPaymentAllowlistMatch(t *testing.T) {
	allow := DefaultPaymentAllowlist()
	cases := []struct {
		host string
		want bool
	}{
		{"js.stripe.com", true},
		{"JS.STRIPE.COM", true},
		{"m.stripe.network", false},
		{"hooks.stripe.com", false},
		{"checkout.stripe.com", true},
		{"foo.checkout.stripe.com", true},
		{"js.stnipe.com", false},
		{"stripe.com", false},
		{"evil-js.stripe.com", false},
		{"js.stripe.com.evil.com", false},
		{"paypal.com", true},
		{"www.paypal.com", true},
		{"checkout.paypal.com", true},
		{"shift4.com", true},
		{"i4m.shift4.com", true},
		{"pay.google.com", true},
		{"squareup.com", true},
		{"web.squarecdn.com", false},
		{"checkout.com", true},
		{"example.com", false},
		{"", false},
	}
	for _, tc := range cases {
		got := HostOnPaymentAllowlist(tc.host, allow)
		if got != tc.want {
			t.Errorf("host %q: got %v want %v", tc.host, got, tc.want)
		}
	}
}

func TestPaymentOverlayETLD(t *testing.T) {
	if !SameSite("https://shop.example.com", "https://checkout.example.com") {
		t.Fatal("same eTLD+1 should match")
	}
	if SameSite("https://order.online", "https://js.stripe.com") {
		t.Fatal("cross-site overlay must not match")
	}
	if RegistrableDomain("js.stripe.com") != "stripe.com" {
		t.Fatalf("stripe eTLD+1: %s", RegistrableDomain("js.stripe.com"))
	}
	if RegistrableDomain("www.example.co.uk") != "example.co.uk" {
		t.Fatalf("co.uk eTLD+1: %s", RegistrableDomain("www.example.co.uk"))
	}
}

func TestDetectPaymentFieldsFromFakeTree(t *testing.T) {
	tree := FrameNode{
		ID: "top", URL: "https://order.online/checkout", Origin: "https://order.online",
		Children: []FrameNode{
			{ID: "stripe", URL: "https://js.stripe.com/v3/elements", Origin: "https://js.stripe.com"},
			{ID: "evil", URL: "https://evil.example/frame", Origin: "https://evil.example"},
		},
	}
	frames := WalkFrames(tree)
	if len(frames) != 3 {
		t.Fatalf("walk %d", len(frames))
	}
	hints := []FieldHint{
		{Autocomplete: "cc-number", Name: "cardnumber", ID: "cardnumber", FrameID: "stripe", FrameOrigin: "https://js.stripe.com"},
		{Name: "cvc", ID: "cvc", FrameID: "stripe", FrameOrigin: "https://js.stripe.com"},
		{Autocomplete: "given-name", ID: "first", FrameID: "top", FrameOrigin: "https://order.online"},
		{Name: "card_number", ID: "pan", FrameID: "evil", FrameOrigin: "https://evil.example"},
	}
	got := DetectPaymentFields(hints)
	kinds := map[string]DetectedField{}
	for _, d := range got {
		kinds[d.Kind] = d
	}
	if kinds["card_number"].FrameOrigin != "https://js.stripe.com" {
		t.Fatalf("autocomplete should win for card_number: %+v", kinds["card_number"])
	}
	if kinds["cvv"].Kind != "cvv" {
		t.Fatalf("cvv heuristic: %+v", got)
	}
	if kinds["given-name"].FrameID != "top" {
		t.Fatalf("contact: %+v", kinds["given-name"])
	}
	if err := GatePaymentFillPlan([]DetectedField{kinds["card_number"], kinds["cvv"]}, "https://order.online", nil); err != nil {
		t.Fatal(err)
	}
	if err := GatePaymentFillPlan([]DetectedField{{Kind: "card_number", FrameOrigin: "https://evil.example"}}, "https://order.online", nil); err == nil {
		t.Fatal("non-allowlisted card field must fail")
	}
	if err := GatePaymentFillPlan([]DetectedField{{Kind: "given-name", FrameOrigin: "https://evil.example"}}, "https://order.online", nil); err == nil {
		t.Fatal("cross-site contact overlay must fail")
	}
}

func TestPaymentVaultRoundTrip(t *testing.T) {
	mem := t.TempDir()
	m := NewManager(mem, DefaultConfig())
	m.SafeStorage = func() (string, bool, error) { return legacyPeanuts, false, nil }
	pan := "4242424242424242"
	if err := m.StorePaymentSecret("russell", "pan", pan); err != nil {
		t.Fatal(err)
	}
	got, err := m.LoadPaymentSecret("russell", "pan")
	if err != nil {
		t.Fatal(err)
	}
	if got != pan {
		t.Fatalf("got %q", got)
	}
	if !m.PaymentSecretPresent("russell", "pan") {
		t.Fatal("present")
	}
	if err := m.DeletePaymentSecrets("russell"); err != nil {
		t.Fatal(err)
	}
	if m.PaymentSecretPresent("russell", "pan") {
		t.Fatal("deleted")
	}
}
