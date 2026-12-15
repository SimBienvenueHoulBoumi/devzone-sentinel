package repair

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/SimBienvenueHoulBoumi/devzone-sentinel/internal/config"
	"github.com/SimBienvenueHoulBoumi/devzone-sentinel/internal/watch"
)

type fakeRestarter struct {
	mu    sync.Mutex
	calls []watch.AppKey
	err   error
}

func (f *fakeRestarter) Restart(_ context.Context, key watch.AppKey, _ time.Time) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, key)
	return f.err
}

func (f *fakeRestarter) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.calls)
}

type fakeRecorder struct {
	mu     sync.Mutex
	events []string
}

func (f *fakeRecorder) Event(_ watch.AppKey, eventType, reason, _ string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.events = append(f.events, eventType+":"+reason)
}

func (f *fakeRecorder) has(s string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, e := range f.events {
		if e == s {
			return true
		}
	}
	return false
}

func TestRepairerRestart(t *testing.T) {
	store := watch.NewStore()
	h := NewHistory(100)
	rest := &fakeRestarter{}
	rec := &fakeRecorder{}
	cfg := config.Config{RepairAfter: 10 * time.Minute, RepairMaxPerHour: 3}
	r := NewRepairer(store, h, rest, rec, cfg, "sentinel-ns")
	now := time.Date(2026, 1, 1, 1, 0, 0, 0, time.UTC)
	r.now = func() time.Time { return now }

	key := watch.AppKey{Kind: watch.KindDeployment, Namespace: "ns", Name: "app"}
	s := watch.AppState{Key: key, Healthy: false, Reason: watch.ReasonCrashLoopBackOff, Since: now.Add(-15 * time.Minute)}
	store.Update(s)

	r.handle(context.Background(), s)

	if rest.count() != 1 {
		t.Fatalf("restart calls=%d want 1", rest.count())
	}
	if !rec.has("Normal:SentinelRestart") {
		t.Fatalf("missing restart event: %+v", rec.events)
	}
	entries := h.Entries()
	if len(entries) != 1 || entries[0].Result != "ok" || entries[0].DryRun {
		t.Fatalf("unexpected entries: %+v", entries)
	}
}

func TestRepairerDryRun(t *testing.T) {
	store := watch.NewStore()
	h := NewHistory(100)
	rest := &fakeRestarter{}
	rec := &fakeRecorder{}
	cfg := config.Config{RepairAfter: 10 * time.Minute, RepairMaxPerHour: 3, DryRun: true}
	r := NewRepairer(store, h, rest, rec, cfg, "")
	now := time.Date(2026, 1, 1, 1, 0, 0, 0, time.UTC)
	r.now = func() time.Time { return now }

	s := watch.AppState{Key: watch.AppKey{Kind: watch.KindDeployment, Namespace: "ns", Name: "app"}, Healthy: false, Reason: watch.ReasonNotReady, Since: now.Add(-15 * time.Minute)}
	r.handle(context.Background(), s)

	if rest.count() != 0 {
		t.Fatalf("restart called in dry-run")
	}
	entries := h.Entries()
	if len(entries) != 1 || !entries[0].DryRun || entries[0].Result != "dry-run" {
		t.Fatalf("unexpected entries: %+v", entries)
	}
}

func TestRepairerGiveUp(t *testing.T) {
	store := watch.NewStore()
	h := NewHistory(100)
	rest := &fakeRestarter{}
	rec := &fakeRecorder{}
	cfg := config.Config{RepairAfter: 10 * time.Minute, RepairMaxPerHour: 1}
	r := NewRepairer(store, h, rest, rec, cfg, "")
	now := time.Date(2026, 1, 1, 1, 0, 0, 0, time.UTC)
	r.now = func() time.Time { return now }
	key := watch.AppKey{Kind: watch.KindDeployment, Namespace: "ns", Name: "app"}
	h.Add(Entry{Time: now.Add(-30 * time.Minute), Key: key, Action: ActionRestart, Result: "ok"})
	s := watch.AppState{Key: key, Healthy: false, Reason: watch.ReasonNotReady, Since: now.Add(-40 * time.Minute)}

	r.handle(context.Background(), s)

	if rest.count() != 0 {
		t.Fatalf("should not restart on give up")
	}
	if !rec.has("Warning:SentinelGaveUp") {
		t.Fatalf("missing giveup event: %+v", rec.events)
	}
}
