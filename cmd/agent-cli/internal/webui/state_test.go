package webui

import "testing"

func TestStateFeedEmitsOnlyChangedSnapshots(t *testing.T) {
	feed := make(stateFeed)
	for _, step := range []struct {
		topic, value string
		want         bool
	}{
		{"status", "waiting", true}, {"status", "waiting", false},
		{"jobs", "running", true}, {"status", "running", true},
		{"jobs", "running", false}, {"jobs", "stopped", true},
		{"status", "waiting", true},
	} {
		raw, got := feed.changed(step.topic, step.value)
		if got != step.want || (got && string(raw) != `"`+step.value+`"`) {
			t.Fatalf("%+v: got %s, %v", step, raw, got)
		}
	}
}
