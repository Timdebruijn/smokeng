package series

import (
	"os"
	"regexp"
	"slices"
	"testing"
)

// The browser's table of series must name the same series as All, in the same
// order. The wire columns follow All and the browser reads them by name, so a
// series missing from the table is a column it silently ignores, and one only
// the table has is a column that never arrives.
//
// Reading the TypeScript from a Go test is unusual; it follows
// internal/store/sendreason_web_test.go, and is the only thing that fails when
// the two lists drift.
func TestWebSeriesTableMatchesAll(t *testing.T) {
	src, err := os.ReadFile("../../web/src/series.ts")
	if err != nil {
		t.Skipf("no frontend source to check against: %v", err)
	}
	block := regexp.MustCompile(`(?s)const SERIES = \{(.*?)\n\} satisfies`).FindSubmatch(src)
	if block == nil {
		t.Fatal("SERIES not found in web/src/series.ts; if it was renamed, rename it here too")
	}
	// A key is a name at two-space indent, opening an object.
	var got []string
	for _, m := range regexp.MustCompile(`(?m)^  (\w+): \{`).FindAllSubmatch(block[1], -1) {
		got = append(got, string(m[1]))
	}
	if !slices.Equal(got, All) {
		t.Errorf("web/src/series.ts names %v, series.All is %v", got, All)
	}
}
