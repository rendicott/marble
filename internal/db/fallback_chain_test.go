package db

import (
	"reflect"
	"testing"
)

func TestModelFallbackChainRoundTrip(t *testing.T) {
	root := t.TempDir()
	d, err := Open(root)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()

	got, err := d.GetModelFallbackChain()
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 0 {
		t.Fatalf("empty default: %v", got)
	}

	now := UTCNow()
	for _, id := range []string{"alpha", "beta"} {
		row := ModelCatalogRow{
			ID: id, DisplayName: id, Model: id + "-m", Kind: "chat",
			ContextLimit: 10000, MaxOutput: 1000, CapTools: true, Enabled: true,
			CreatedAt: now, UpdatedAt: now,
		}
		if err := ValidateModelCatalog(&row, 512); err != nil {
			t.Fatal(err)
		}
		if err := d.InsertModelCatalog(row); err != nil {
			t.Fatal(err)
		}
	}

	want := []string{"beta", "alpha", "process"}
	if err := d.SetModelFallbackChain(want); err != nil {
		t.Fatal(err)
	}
	got, err = d.GetModelFallbackChain()
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v want %v", got, want)
	}

	if err := d.SetModelFallbackChain([]string{"missing"}); err == nil {
		t.Fatal("expected missing catalog id to fail")
	}
	if err := d.SetModelFallbackChain([]string{"alpha", "alpha"}); err == nil {
		t.Fatal("expected duplicate to fail")
	}

	if err := d.DeleteModelCatalog("beta"); err != nil {
		t.Fatal(err)
	}
	got, err = d.GetModelFallbackChain()
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, []string{"alpha", "process"}) {
		t.Fatalf("after delete got %v", got)
	}

	if err := d.SetModelFallbackChain(nil); err != nil {
		t.Fatal(err)
	}
	got, err = d.GetModelFallbackChain()
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 0 {
		t.Fatalf("cleared chain: %v", got)
	}
}
