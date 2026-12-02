package ingest

import (
	"fmt"
	"slices"
	"testing"
)

// Regression pin, not a specification: the batch schema is a wire format an
// older agent also speaks, so its fields, order, types and nullability must
// not move by accident. The list is written out by hand on purpose. The series
// columns are generated from series.All, and a test that generated its
// expectation the same way would pass whatever the generator did.
func TestBatchSchemaIsPinned(t *testing.T) {
	want := []string{
		`target_id int64 false`,
		`ts timestamp[s, tz=UTC] false`,
		`sent uint16 false`,
		`received uint16 false`,
		`flags uint8 false`,
		`samples list<item: uint32, nullable> false`,
		`icmp_error uint16 true`,
		`send_error uint8 true`,
		`loss_mask binary true`,
		`family uint8 true`,
		`ipdv_send list<item: int32, nullable> true`,
		`ipdv_receive list<item: int32, nullable> true`,
		`server_processing list<item: int32, nullable> true`,
		`phase_connect list<item: int32, nullable> true`,
		`phase_tls list<item: int32, nullable> true`,
		`phase_wait list<item: int32, nullable> true`,
		`clock_offset list<item: int32, nullable> true`,
		`probe_error uint16 true`,
	}
	var got []string
	for _, f := range BatchSchema.Fields() {
		got = append(got, fmt.Sprintf("%s %s %v", f.Name, f.Type, f.Nullable))
	}
	if !slices.Equal(got, want) {
		t.Errorf("BatchSchema changed:\n got %q\nwant %q", got, want)
	}
}
