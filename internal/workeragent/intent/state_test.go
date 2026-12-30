package intent

import (
	"fmt"
	"strings"
	"testing"
)

func TestIntentTree(t *testing.T) {
	var s State
	apply := func(tool, seq, args string) View {
		t.Helper()
		next, v, err := s.Apply(tool, seq, []byte(args))
		if err != nil {
			t.Fatal(err)
		}
		s = next
		return v
	}
	apply(Set, "1", `{"intent":"Manage goal","id":null,"purpose":"recover workspace","parent_id":null,"reason":null}`)
	v := apply(Set, "2", `{"intent":"Manage goal","purpose":"check keys","parent_id":"i1","reason":"test handoff"}`)
	if len(v.Path) != 2 || v.Path[0].ID != "i1" || v.Focus != "i2" || v.Path[1].Reason != "test handoff" {
		t.Fatal(v)
	}
	apply(Set, "3", `{"intent":"Manage goal","purpose":"incident"}`)
	v = apply(Get, "4", `{"intent":"Manage goal","id":"i2"}`)
	if len(v.Path) != 2 || v.Focus != "i3" {
		t.Fatal(v)
	}
	before := s.Snapshot()
	for _, bad := range []struct{ name, args string }{
		{Set, `{"intent":"Manage goal","id":"i1","parent_id":"i2","purpose":"cycle"}`},
		{Set, `{"intent":"Manage goal","parent_id":"other","purpose":"orphan"}`},
		{Set, `{"intent":"Manage goal","purpose":" "}`}, {Set, `{"intent":"Manage goal","purpose":"` + strings.Repeat("验", MaxText+1) + `"}`},
		{Clear, `{"intent":"Manage goal","id":"i1"}`}, {Clear, `{"intent":"Clear goal"}`}, {Get, `{"intent":"Manage goal","id":"missing"}`}, {Get, `{"intent":"Manage goal","other":1}`}, {Get, `{}{}`},
	} {
		if _, _, err := s.Apply(bad.name, "5", []byte(bad.args)); err == nil || s.Snapshot() != before {
			t.Fatal(bad)
		}
	}
	apply(Set, "6", `{"intent":"Manage goal","id":"i2","parent_id":"i1","purpose":"check permissions"}`)
	v = apply(Clear, "7", `{"intent":"Manage goal","id":"i2"}`)
	if v.Focus != "i1" || len(v.Path) != 1 {
		t.Fatal(v)
	}
	v = apply(Get, "8", `{"intent":"Manage goal","id":null}`)
	if len(v.Nodes) != 2 || v.Nodes[1].ID != "i3" {
		t.Fatal(v)
	}
	apply(Clear, "9", `{"intent":"Manage goal","id":"i3"}`)
	apply(Clear, "10", `{"intent":"Manage goal","id":"i1"}`)
	if s.Snapshot() != "" {
		t.Fatal(s)
	}
	for i := range MaxNodes {
		apply(Set, fmt.Sprint(i), `{"intent":"Manage goal","purpose":"test"}`)
	}
	if _, _, err := s.Apply(Set, "overflow", []byte(`{"intent":"Manage goal","purpose":"test"}`)); err == nil {
		t.Fatal("unbounded intents")
	}
}
