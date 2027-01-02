package tools

import "testing"

func TestModelFallbackChainSpecPresent(t *testing.T) {
	found := false
	for _, s := range allSpecs() {
		if s.Function.Name == "model_fallback_chain" {
			found = true
			break
		}
	}
	if !found {
		t.Fatal("model_fallback_chain missing from allSpecs")
	}
}
