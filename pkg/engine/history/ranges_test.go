package history

import (
	"encoding/json"
	"slices"
	"testing"
)

func TestIntervals(t *testing.T) {
	for mask := 0; mask < 256; mask++ {
		var old, delta []Seq
		for n := Seq(8); n > 0; n-- {
			if mask&(1<<(n-1)) != 0 {
				if n%2 == 0 {
					old = append(old, n)
				} else {
					delta = append(delta, n, n)
				}
			}
		}
		r := Ranges{{1, 8}}.Without(old).Without(delta)
		if !r.Valid(8) {
			t.Fatal(mask, r)
		}
		for n := Seq(1); n <= 8; n++ {
			if r.Contains(n) == (mask&(1<<(n-1)) != 0) {
				t.Fatal(mask, n, r)
			}
		}
	}
	for _, r := range []Ranges{{{0, 1}}, {{2, 1}}, {{1, 9}}, {{1, 2}, {3, 4}}, {{1, 3}, {3, 5}}, {{6, 7}, {2, 4}}} {
		if r.Valid(8) {
			t.Fatalf("invalid ranges accepted: %v", r)
		}
	}
}

func TestMillionEntryContext(t *testing.T) {
	const end = 1_000_000
	retained := Ranges{{1, 3}, {end - 19, end}}
	view := Selection{Through: end, Retained: retained}
	raw, err := json.Marshal(retained)
	if err != nil || len(raw) > 80 || !slices.Equal(view.Active(end+10), Ranges{{1, 3}, {end - 19, end + 10}}) {
		t.Fatal(string(raw), err)
	}
	t.Logf("history=%d retained=23 ranges=%d serialized_bytes=%d", end, len(retained), len(raw))
}
