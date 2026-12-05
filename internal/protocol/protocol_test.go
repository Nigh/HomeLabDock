package protocol

import (
	"reflect"
	"testing"
)

func TestValidateAndNegotiateFeatures(t *testing.T) {
	offered := []string{CapabilityRefresh, "future_client_feature", CapabilityServiceActionDockerRestart}
	if err := ValidateFeatures(offered); err != nil {
		t.Fatal(err)
	}
	if got, want := NegotiateFeatures(offered), []string{CapabilityRefresh, CapabilityServiceActionDockerRestart}; !reflect.DeepEqual(got, want) {
		t.Fatalf("negotiated features = %v, want %v", got, want)
	}
	if !HasFeature(offered, CapabilityRefresh) || HasFeature(offered, CapabilityTerminalPTY) {
		t.Fatalf("feature membership did not match %v", offered)
	}
}

func TestValidateFeaturesRejectsMalformedLists(t *testing.T) {
	cases := [][]string{
		{""},
		{" refresh_observations"},
		{"feature with spaces"},
		{"duplicate", "duplicate"},
		{string(make([]byte, MaxFeatureLength+1))},
	}
	for _, features := range cases {
		if err := ValidateFeatures(features); err == nil {
			t.Fatalf("invalid feature list accepted: %q", features)
		}
	}
	features := make([]string, MaxFeatures+1)
	for i := range features {
		features[i] = "feature" + string(rune('a'+i))
	}
	if err := ValidateFeatures(features); err == nil {
		t.Fatal("oversized feature list accepted")
	}
}

func TestServiceActionCapabilityIsExplicit(t *testing.T) {
	if got := ServiceActionCapability("docker", "restart"); got != CapabilityServiceActionDockerRestart {
		t.Fatalf("Docker restart capability = %q", got)
	}
	if got := ServiceActionCapability("systemd", "restart"); got != "" {
		t.Fatalf("unsupported runtime capability = %q", got)
	}
}
