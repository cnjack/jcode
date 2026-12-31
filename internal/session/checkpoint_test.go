package session

import (
	"testing"

	"github.com/cloudwego/eino/schema"
)

func TestInvalidCheckpointsFallBackToLastGoodState(t *testing.T) {
	var entries []Entry
	for _, u := range []string{"首轮", "two", "three", "four", "five", "six"} {
		entries = append(entries, Entry{Type: EntryUser, Content: u}, Entry{Type: EntryAssistant, Content: "answer"})
	}
	h := ReconstructState(entries).History
	c := HistoryCheckpoint{Version: 1, Users: 6, Covered: 4, Preserved: []int{0, 2}, Source: CheckpointSource(h), Before: 1000, After: 300}
	entries = append(entries, Entry{Type: EntryCompact, Summary: "valid", Checkpoint: &c})
	good := ReconstructState(entries)
	if good.Checkpoint == nil || good.Checkpoint.Through != 4 || good.Checkpoint.Preserved[1] != 3 || len(good.History) != 7 || good.History[2].Role != schema.Assistant {
		t.Fatal("invalid original ordinals")
	}
	cp := HistoryCheckpoint{Version: 1, Users: 4, Covered: 2, Preserved: []int{0}, Source: CheckpointSource(good.History), Before: 300, After: 100}
	for _, mutate := range []func(*HistoryCheckpoint){
		func(c *HistoryCheckpoint) { c.Version++ }, func(c *HistoryCheckpoint) { c.Source = "bad" },
		func(c *HistoryCheckpoint) { c.Users++ }, func(c *HistoryCheckpoint) { c.Preserved = []int{0, 0} },
		func(c *HistoryCheckpoint) { c.Preserved = []int{0, 2} }, func(c *HistoryCheckpoint) { c.After = c.Before },
		func(c *HistoryCheckpoint) { c.Covered = 3 },
	} {
		bad := cp
		mutate(&bad)
		got := ReconstructState(append(entries, Entry{Type: EntryCompact, Summary: "invalid", Checkpoint: &bad}))
		if len(got.History) != 7 || got.History[2].Content != good.History[2].Content {
			t.Errorf("accepted invalid %+v", bad)
		}
	}
}
