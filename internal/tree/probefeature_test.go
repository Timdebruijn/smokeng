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

// Pins the error text an operator sees for an unknown type: the core types,
// then the later ones, joined with "or".
func TestUnknownProbeTypeErrorListsEveryType(t *testing.T) {
	err := probeTypeTarget("future").Validate()
	want := `tree: probe_type must be icmp, dns, tcp, http, https, irtt, ntp, doh, stamp or quic, got "future"`
	if err == nil || err.Error() != want {
		t.Errorf("error = %v, want %q", err, want)
	}
}

// Protects a later type being valid, having its feature word, and a core or
// unknown type having none (so only a later type is ever gated).
func TestALaterProbeTypeValidatesAndHasAFeatureWord(t *testing.T) {
	if err := probeTypeTarget("future").Validate(); err == nil {
		t.Fatal("future validated before it was added")
	}
	withLaterProbeType(t, "future")
	if err := probeTypeTarget("future").Validate(); err != nil {
		t.Errorf("a later type does not validate: %v", err)
	}
	err := probeTypeTarget("other").Validate()
	if err == nil || !strings.Contains(err.Error(), "quic or future, got") {
		t.Errorf("error = %v, want the later type listed", err)
	}
	for pt, want := range map[string]string{"future": "probe-future", "ntp": "probe-ntp", "doh": "probe-doh", "stamp": "probe-stamp", "quic": "probe-quic", "icmp": "", "irtt": "", "nonsense": ""} {
		if got := ProbeFeature(pt); got != want {
			t.Errorf("ProbeFeature(%q) = %q, want %q", pt, got, want)
		}
	}
}
