package repair

import (
	"testing"
	"time"

	"github.com/SimBienvenueHoulBoumi/devzone-sentinel/internal/watch"
)

func TestHistoryAddAndEntries(t *testing.T) {
	h := NewHistory(3)
	k := watch.AppKey{Kind: watch.KindDeployment, Namespace: "ns", Name: "a"}
	t1 := time.Unix(1, 0)
	t2 := time.Unix(2, 0)
	t3 := time.Unix(3, 0)
	t4 := time.Unix(4, 0)
	h.Add(Entry{Time: t1, Key: k, Action: ActionRestart, Result: "ok"})
	h.Add(Entry{Time: t2, Key: k, Action: ActionRestart, Result: "ok"})
	h.Add(Entry{Time: t3, Key: k, Action: ActionRestart, Result: "ok"})
	h.Add(Entry{Time: t4, Key: k, Action: ActionRestart, Result: "ok"})

	entries := h.Entries()
	if len(entries) != 3 {
		t.Fatalf("len=%d want 3", len(entries))
	}
	if !entries[0].Time.Equal(t4) || !entries[2].Time.Equal(t2) {
		t.Fatalf("order wrong: %+v", entries)
	}
}

func TestHistoryCountSince(t *testing.T) {
	h := NewHistory(10)
	k := watch.AppKey{Kind: watch.KindDeployment, Namespace: "ns", Name: "a"}
	other := watch.AppKey{Kind: watch.KindDeployment, Namespace: "ns", Name: "b"}
	now := time.Date(2026, 1, 1, 1, 0, 0, 0, time.UTC)
	h.Add(Entry{Time: now.Add(-2 * time.Hour), Key: k, Action: ActionRestart, Result: "ok"})
	h.Add(Entry{Time: now.Add(-30 * time.Minute), Key: k, Action: ActionRestart, Result: "ok"})
	h.Add(Entry{Time: now.Add(-10 * time.Minute), Key: k, Action: ActionRestart, Result: "ok", DryRun: true})
	h.Add(Entry{Time: now.Add(-5 * time.Minute), Key: other, Action: ActionRestart, Result: "ok"})
	h.Add(Entry{Time: now.Add(-5 * time.Minute), Key: k, Action: ActionGiveUp, Result: "ok"})

	got := h.CountSince(k, now.Add(-1*time.Hour))
	if got != 1 {
		t.Fatalf("count=%d want 1 (only effective restart in window)", got)
	}
}
