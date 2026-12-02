package api

import (
	"fmt"
	"slices"
	"testing"

	"github.com/apache/arrow-go/v18/arrow"
)

// Regression pins, not a specification: the two read schemas are wire formats
// the browser decodes by name, so their fields, order, types and nullability
// must not move by accident. The lists are written out by hand on purpose. The
// series columns are generated from series.All, and a test that generated its
// expectation the same way would pass whatever the generator did.
func TestReadSchemasArePinned(t *testing.T) {
	for _, c := range []struct {
		name   string
		schema *arrow.Schema
		want   []string
	}{
		{"measurementsSchema", measurementsSchema, []string{
			`ts timestamp[s, tz=UTC] false`,
			`sent uint16 false`,
			`received uint16 false`,
			`flags uint8 false`,
			`samples list<item: uint32, nullable> false`,
			`icmp_error uint16 true`,
			`send_error uint8 true`,
			`loss_positions list<item: uint16, nullable> true`,
			`loss_window uint8 true`,
			`ipdv_send list<item: int32, nullable> true`,
			`ipdv_receive list<item: int32, nullable> true`,
			`server_processing list<item: int32, nullable> true`,
			`phase_connect list<item: int32, nullable> true`,
			`phase_tls list<item: int32, nullable> true`,
			`phase_wait list<item: int32, nullable> true`,
			`clock_offset list<item: int32, nullable> true`,
			`probe_error uint16 true`,
		}},
		{"pooledSchema", pooledSchema, []string{
			`ts timestamp[s, tz=UTC] false`,
			`ts_end timestamp[s, tz=UTC] false`,
			`rounds uint32 false`,
			`sent uint64 false`,
			`received uint64 false`,
			`flags uint8 false`,
			`flagged uint32 false`,
			`positional uint32 false`,
			`quantiles list<item: uint32, nullable> false`,
			`ipdv_send list<item: int32, nullable> true`,
			`ipdv_receive list<item: int32, nullable> true`,
			`server_processing list<item: int32, nullable> true`,
			`phase_connect list<item: int32, nullable> true`,
			`phase_tls list<item: int32, nullable> true`,
			`phase_wait list<item: int32, nullable> true`,
			`clock_offset list<item: int32, nullable> true`,
			`probe_error uint16 true`,
			`icmp_error uint16 true`,
			`send_error uint8 true`,
		}},
	} {
		var got []string
		for _, f := range c.schema.Fields() {
			got = append(got, fmt.Sprintf("%s %s %v", f.Name, f.Type, f.Nullable))
		}
		if !slices.Equal(got, c.want) {
			t.Errorf("%s changed:\n got %q\nwant %q", c.name, got, c.want)
		}
	}
}
