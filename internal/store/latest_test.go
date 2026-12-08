package store

import (
	"context"
	"math/rand/v2"
	"path/filepath"
	"slices"
	"testing"

	"github.com/timdebruijn/smokeng/internal/tree"
)

func TestLatestIntervalsReturnsTheNewestRowPerSeries(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "latest.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ctx := context.Background()
	err = s.WriteMeasurements(ctx, []Measurement{
		{TargetID: 7, Family: tree.FamilyV4, TS: 60, Sent: 3, Received: 3, Samples: []uint32{1, 2, 3}},
		{TargetID: 7, Family: tree.FamilyV4, TS: 120, Sent: 3, Received: 2, Flags: FlagClockStep, Samples: []uint32{4000, 5000}},
		{TargetID: 7, Family: tree.FamilyV6, TS: 30, Sent: 3, Received: 0, Samples: nil},
		{TargetID: 7, AgentID: 0, Family: tree.FamilyV4, TS: 90, Sent: 3, Received: 3, Samples: []uint32{9, 9, 9}},
	})
	if err != nil {
		t.Fatal(err)
	}
	v4, v6, none := SeriesKey{7, 0, tree.FamilyV4}, SeriesKey{7, 0, tree.FamilyV6}, SeriesKey{8, 0, tree.FamilyV4}
	got, err := s.LatestIntervals(ctx, []SeriesKey{v4, v6, none})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("got %d series, want 2 (the third has no rows): %v", len(got), got)
	}
	m := got[v4]
	if m.TS != 120 || m.Sent != 3 || m.Received != 2 || m.Flags != FlagClockStep || !slices.Equal(m.Samples, []uint32{4000, 5000}) {
		t.Errorf("v4 = %+v, want the interval at 120", m)
	}
	if got[v6].TS != 30 || len(got[v6].Samples) != 0 {
		t.Errorf("v6 = %+v, want the empty interval at 30", got[v6])
	}
	if _, ok := got[none]; ok {
		t.Error("a series with no rows must be absent")
	}
}

// BenchmarkLatestIntervals is what GET /api/v1/status pays to find the newest
// interval of ~200 series that each hold a day of 60 s intervals. "seek" is the
// implementation; "group" is the one-query alternative, kept to show why not.
func BenchmarkLatestIntervals(b *testing.B) {
	s, err := Open(filepath.Join(b.TempDir(), "latest.db"))
	if err != nil {
		b.Fatal(err)
	}
	defer s.Close()
	rng := rand.New(rand.NewPCG(1, 2))
	var keys []SeriesKey
	for tid := int64(1); tid <= 100; tid++ {
		for _, f := range []tree.Family{tree.FamilyV4, tree.FamilyV6} {
			keys = append(keys, SeriesKey{tid, 0, f})
		}
	}
	for _, k := range keys {
		var ms []Measurement
		for i := range 1440 {
			samples := make([]uint32, 20)
			for j := range samples {
				samples[j] = uint32(9000 + rng.IntN(3000))
			}
			slices.Sort(samples)
			ms = append(ms, Measurement{TargetID: k.TargetID, AgentID: k.AgentID, Family: k.Family, TS: int64(i+1) * 60, Sent: 20, Received: 20, Samples: samples})
		}
		if err := s.WriteMeasurements(b.Context(), ms); err != nil {
			b.Fatal(err)
		}
	}
	b.Run("seek", func(b *testing.B) {
		for b.Loop() {
			got, err := s.LatestIntervals(b.Context(), keys)
			if err != nil || len(got) != len(keys) {
				b.Fatalf("%d series, %v", len(got), err)
			}
		}
	})
	b.Run("group", func(b *testing.B) {
		for b.Loop() {
			rows, err := s.db.QueryContext(b.Context(), `
				SELECT target_id, agent_id, family, MAX(ts), sent, received, flags, samples
				FROM measurements GROUP BY target_id, agent_id, family`)
			if err != nil {
				b.Fatal(err)
			}
			n := 0
			for rows.Next() {
				var k SeriesKey
				var m Measurement
				var blob []byte
				if err := rows.Scan(&k.TargetID, &k.AgentID, &k.Family, &m.TS, &m.Sent, &m.Received, &m.Flags, &blob); err != nil {
					b.Fatal(err)
				}
				n++
			}
			rows.Close()
			if n != len(keys) {
				b.Fatalf("%d series", n)
			}
		}
	})
}
