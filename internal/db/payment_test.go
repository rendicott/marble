package db

import "testing"

func TestPaymentProfilesSchemaAndCRUD(t *testing.T) {
	d, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if d.Mode != ModeNormal {
		t.Fatalf("mode %s %s", d.Mode, d.Reason)
	}
	ver, err := d.readSchemaVersion()
	if err != nil {
		t.Fatal(err)
	}
	if ver != CurrentSchemaVersion {
		t.Fatalf("schema %d want %d", ver, CurrentSchemaVersion)
	}
	if err := d.UpsertPaymentProfile(PaymentProfile{
		ID: "russell", Label: "Russell", HolderName: "Russell", CardBrand: "Visa", CardLast4: "4242", CardExpiry: "12/30",
	}); err != nil {
		t.Fatal(err)
	}
	got, err := d.GetPaymentProfile("russell")
	if err != nil {
		t.Fatal(err)
	}
	if got.CardLast4 != "4242" || got.Label != "Russell" {
		t.Fatalf("%+v", got)
	}
	list, err := d.ListPaymentProfiles()
	if err != nil || len(list) != 1 {
		t.Fatalf("list %v %v", list, err)
	}
	if err := d.SetPaymentAllowlist([]string{"js.stripe.com", "*.shift4.com"}); err != nil {
		t.Fatal(err)
	}
	if d.PaymentAllowlistJSON() == "" {
		t.Fatal("allowlist missing")
	}
	if err := d.DeletePaymentProfile("russell"); err != nil {
		t.Fatal(err)
	}
}
