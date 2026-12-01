package tree

import (
	"strings"
	"testing"
)

func withLaterProbeType(t *testing.T, name string) {
	t.Helper()
	old := LaterProbeTypes
	LaterProbeTypes = append(append([]string{}, old...), name)
	t.Cleanup(func() { LaterProbeTypes = old })
}

func probeTypeTarget(pt string) *Target {
	return &Target{ParentID: new(int64(1)), Name: "x", Host: new("example.net"),
		AddressFamily: new("v4"), Settings: Settings{ProbeType: &pt}}
}

// Protects the error text an operator and the API tests already see while no
// later type exists: it must stay what it was.
func TestUnknownProbeTypeErrorIsUnchangedWithoutLaterTypes(t *testing.T) {
	err := probeTypeTarget("stamp").Validate()
	want := `tree: probe_type must be icmp, dns, tcp, http, https or irtt, got "stamp"`
	if err == nil || err.Error() != want {
		t.Errorf("error = %v, want %q", err, want)
	}
}

// Protects a later type being valid, having its feature word, and a core or
// unknown type having none (so only a later type is ever gated).
func TestALaterProbeTypeValidatesAndHasAFeatureWord(t *testing.T) {
	if err := probeTypeTarget("stamp").Validate(); err == nil {
		t.Fatal("stamp validated before it was added")
	}
	withLaterProbeType(t, "stamp")
	if err := probeTypeTarget("stamp").Validate(); err != nil {
		t.Errorf("a later type does not validate: %v", err)
	}
	err := probeTypeTarget("other").Validate()
	if err == nil || !strings.Contains(err.Error(), "irtt or stamp, got") {
		t.Errorf("error = %v, want the later type listed", err)
	}
	for pt, want := range map[string]string{"stamp": "probe-stamp", "icmp": "", "irtt": "", "nonsense": ""} {
		if got := ProbeFeature(pt); got != want {
			t.Errorf("ProbeFeature(%q) = %q, want %q", pt, got, want)
		}
	}
}
