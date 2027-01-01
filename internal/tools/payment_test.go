package tools

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/rendicott/marble/internal/db"
)

func paymentTestRegistry(t *testing.T, fc *p1FakeChrome) *Registry {
	t.Helper()
	r := p3Registry(t, fc)
	sqldb, err := db.Open(r.Browser.MemoryRoot)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sqldb.Close() })
	r.PaymentDB = sqldb
	return r
}

func TestPaymentProfilesRegistered(t *testing.T) {
	foundP, foundF := false, false
	for _, s := range allSpecs() {
		if s.Function.Name == "payment_profiles" {
			foundP = true
		}
		if s.Function.Name == "payment_fill" {
			foundF = true
		}
	}
	if !foundP || !foundF {
		t.Fatal("payment tools missing from specs")
	}
}

func TestPaymentCreateRedactsPAN(t *testing.T) {
	fc := startP1FakeChrome(t)
	r := paymentTestRegistry(t, fc)
	pan := "4242424242424242"
	cvv := "123"
	out := r.Execute("payment_profiles", `{"action":"create","id":"russell","label":"Russell","holder_name":"Russell","pan":"`+pan+`","cvv":"`+cvv+`","card_expiry":"12/30"}`, nil)
	if strings.Contains(out, pan) {
		t.Fatalf("create leaked PAN: %s", out)
	}
	if strings.Contains(out, `"cvv"`) {
		t.Fatalf("create result mentioned cvv field: %s", out)
	}
	if strings.Contains(out, "error:") {
		t.Fatalf("create: %s", out)
	}
	if !strings.Contains(out, "4242") {
		t.Fatalf("expected last4: %s", out)
	}
	got := r.Execute("payment_profiles", `{"action":"get","id":"russell"}`, nil)
	if strings.Contains(got, pan) {
		t.Fatalf("get leaked secret: %s", got)
	}
	listed := r.Execute("payment_profiles", `{"action":"list"}`, nil)
	if strings.Contains(listed, pan) {
		t.Fatalf("list leaked PAN: %s", listed)
	}
	upd := r.Execute("payment_profiles", `{"action":"update","id":"russell","pan":"`+pan+`","cvv":"999"}`, nil)
	if strings.Contains(upd, pan) || strings.Contains(upd, "999") {
		t.Fatalf("update leaked secret: %s", upd)
	}
	red := RedactPasswordArgs(`{"action":"create","id":"russell","pan":"` + pan + `","cvv":"` + cvv + `"}`)
	if strings.Contains(red, pan) || strings.Contains(red, cvv) {
		t.Fatalf("args redact failed: %s", red)
	}
}

func TestPaymentFillConfirmAbortNoKeystrokes(t *testing.T) {
	fc := startP1FakeChrome(t)
	fc.url = "https://checkout.stripe.com/c/pay"
	r := paymentTestRegistry(t, fc)
	pan := "4242424242424242"
	out := r.Execute("payment_profiles", `{"action":"create","id":"russell","label":"Russell","pan":"`+pan+`","cvv":"123","card_expiry":"12/30"}`, nil)
	if strings.Contains(out, "error:") {
		t.Fatalf("create: %s", out)
	}
	tc := &TurnContext{SessionID: "sess-pay"}
	if _, err := r.Browser.Ensure(context.Background(), "sess-pay", "", false); err != nil {
		t.Fatal(err)
	}

	done := make(chan string, 1)
	go func() {
		done <- r.Execute("payment_fill", `{"profile":"russell"}`, tc)
	}()
	var id string
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		list := r.Confirms.List("sess-pay")
		if len(list) == 1 {
			id = list[0].ID
			if list[0].Risk != "money" {
				t.Fatalf("risk %s", list[0].Risk)
			}
			if !strings.Contains(list[0].Prompt, "4242") || !strings.Contains(list[0].Prompt, "checkout.stripe.com") {
				t.Fatalf("prompt %s", list[0].Prompt)
			}
			if strings.Contains(list[0].Prompt, pan) {
				t.Fatal("confirm prompt leaked PAN")
			}
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if id == "" {
		select {
		case got := <-done:
			t.Fatalf("confirm never appeared; fill returned %s", got)
		default:
			t.Fatal("confirm never appeared")
		}
	}
	if err := r.Confirms.Resolve(id, false); err != nil {
		t.Fatal(err)
	}
	select {
	case got := <-done:
		if strings.Contains(got, pan) {
			t.Fatalf("deny leaked PAN: %s", got)
		}
		if !strings.Contains(got, `"accepted":false`) && !strings.Contains(got, `"accepted": false`) {
			t.Fatalf("deny result: %s", got)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("deny did not return")
	}
	fc.mu.Lock()
	native := fc.native
	fc.mu.Unlock()
	if native != "" {
		t.Fatalf("deny must send no keystrokes, typed %q", native)
	}
}

func TestPaymentFillRefusesNonAllowlistedOrigin(t *testing.T) {
	fc := startP1FakeChrome(t)
	fc.url = "https://evil.example/checkout"
	r := paymentTestRegistry(t, fc)
	_ = r.Execute("payment_profiles", `{"action":"create","id":"russell","pan":"4242424242424242","cvv":"123"}`, nil)
	tc := &TurnContext{SessionID: "sess-bad"}
	if _, err := r.Browser.Ensure(context.Background(), "sess-bad", "", false); err != nil {
		t.Fatal(err)
	}
	out := r.Execute("payment_fill", `{"profile":"russell"}`, tc)
	if !strings.Contains(out, "non-allowlisted") {
		t.Fatalf("expected origin gate, got %s", out)
	}
	fc.mu.Lock()
	native := fc.native
	fc.mu.Unlock()
	if native != "" {
		t.Fatalf("gate must send no keystrokes, typed %q", native)
	}
}
