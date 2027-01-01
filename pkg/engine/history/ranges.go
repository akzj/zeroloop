package history

import (
	"slices"
	"sort"
)

// Range is inclusive. Ranges are ordered, disjoint and non-adjacent.
type Range struct{ First, Last Seq }
type Ranges []Range

func (r Ranges) Valid(through Seq) bool {
	var last Seq
	for i, s := range r {
		if s.First <= last || (i > 0 && s.First-last == 1) || s.Last < s.First || s.Last > through {
			return false
		}
		last = s.Last
	}
	return true
}

// Selection pins the last frozen prefix. Retained holds the positive set of
// message IDs loaded from its immutable snapshot, encoded as inclusive runs.
// A nil selection means no snapshot. An empty retained set keeps only the delta.
type Selection struct {
	Key      string `json:"key"`
	Through  Seq    `json:"through"`
	Retained Ranges `json:"-"`
}

func All(through Seq) Ranges {
	if through == 0 {
		return nil
	}
	return Ranges{{1, through}}
}

func (s *Selection) Active(through Seq) Ranges {
	var base Seq
	var spans Ranges
	if s != nil {
		base, spans = s.Through, s.Retained
	}
	if base >= through {
		return spans
	}
	spans = slices.Clone(spans)
	if n := len(spans); n > 0 && spans[n-1].Last == base {
		spans[n-1].Last = through
		return spans
	}
	return append(spans, Range{base + 1, through})
}

// Without applies a single compaction decision to the current view only.
func (r Ranges) Without(drop []Seq) Ranges {
	if len(drop) == 0 {
		return r
	}
	ids := slices.Clone(drop)
	slices.Sort(ids)
	var kept Ranges
	for _, span := range r {
		first := span.First
		for len(ids) > 0 && ids[0] <= span.Last {
			id := ids[0]
			ids = ids[1:]
			if id < first {
				continue
			}
			if id > first {
				kept = append(kept, Range{first, id - 1})
			}
			if id == span.Last {
				first = 0
				break
			}
			first = id + 1
		}
		if first != 0 {
			kept = append(kept, Range{first, span.Last})
		}
	}
	return kept
}

func (r Ranges) Contains(seq Seq) bool {
	i := sort.Search(len(r), func(i int) bool { return r[i].Last >= seq })
	return i < len(r) && r[i].First <= seq
}
