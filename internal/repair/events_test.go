package repair

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/SimBienvenueHoulBoumi/devzone-sentinel/internal/config"
	"github.com/SimBienvenueHoulBoumi/devzone-sentinel/internal/events"
	"github.com/SimBienvenueHoulBoumi/devzone-sentinel/internal/watch"
)

// recordPublisher garde les événements publiés par le réparateur.
type recordPublisher struct {
	mu     sync.Mutex
	events []events.Event
}

func (r *recordPublisher) Publish(e events.Event) events.Event {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.events = append(r.events, e)
	return e
}

func (r *recordPublisher) all() []events.Event {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]events.Event(nil), r.events...)
}

// newPublishingRepairer crée un réparateur sur un faux restarter, branché sur un faux bus.
func newPublishingRepairer(t *testing.T, rest Restarter, cfg config.Config) (*Repairer, *recordPublisher) {
	t.Helper()
	pub := &recordPublisher{}
	r := NewRepairer(watch.NewStore(), NewHistory(100), rest, nil, cfg, "").WithEvents(pub)
	r.now = func() time.Time { return time.Date(2026, 1, 1, 1, 0, 0, 0, time.UTC) }
	return r, pub
}

// crashedState est l'état d'un Deployment en erreur depuis assez longtemps pour être réparé.
func crashedState(now time.Time) watch.AppState {
	return watch.AppState{
		Key:    watch.AppKey{Kind: watch.KindDeployment, Namespace: "shop", Name: "api"},
		Reason: watch.ReasonCrashLoopBackOff,
		Since:  now.Add(-15 * time.Minute),
	}
}

func TestRepairPublishesSuccessfulRestart(t *testing.T) {
	cfg := config.Config{RepairAfter: 10 * time.Minute, RepairMaxPerHour: 3}
	r, pub := newPublishingRepairer(t, &fakeRestarter{}, cfg)

	r.handle(context.Background(), crashedState(r.now()))

	got := pub.all()
	if len(got) != 1 || got[0].Kind != events.KindRepair || got[0].Severity != events.SeverityInfo {
		t.Fatalf("événements=%+v, veut un repair info", got)
	}
	if got[0].Subject != "shop/api" || got[0].Source != events.SourceSentinel {
		t.Fatalf("sujet/source=%q/%q", got[0].Subject, got[0].Source)
	}
}

func TestRepairPublishesFailedRestartAsWarning(t *testing.T) {
	cfg := config.Config{RepairAfter: 10 * time.Minute, RepairMaxPerHour: 3}
	r, pub := newPublishingRepairer(t, &fakeRestarter{err: errors.New("forbidden")}, cfg)

	r.handle(context.Background(), crashedState(r.now()))

	got := pub.all()
	if len(got) != 1 || got[0].Severity != events.SeverityWarning || !strings.Contains(got[0].Message, "forbidden") {
		t.Fatalf("événements=%+v, veut un repair warning portant l'erreur", got)
	}
}

func TestRepairPublishesDryRunAsInfo(t *testing.T) {
	cfg := config.Config{RepairAfter: 10 * time.Minute, RepairMaxPerHour: 3, DryRun: true}
	rest := &fakeRestarter{}
	r, pub := newPublishingRepairer(t, rest, cfg)

	r.handle(context.Background(), crashedState(r.now()))

	got := pub.all()
	if rest.count() != 0 {
		t.Fatalf("redémarrage appelé en dry-run")
	}
	if len(got) != 1 || got[0].Kind != events.KindRepair || got[0].Severity != events.SeverityInfo {
		t.Fatalf("événements=%+v, veut un repair info (dry-run)", got)
	}
}

func TestRepairPublishesGiveUpAsWarning(t *testing.T) {
	cfg := config.Config{RepairAfter: 10 * time.Minute, RepairMaxPerHour: 1}
	rest := &fakeRestarter{}
	r, pub := newPublishingRepairer(t, rest, cfg)
	now := r.now()
	// Quota déjà atteint : une réparation dans l'heure.
	r.history.Add(Entry{Time: now.Add(-30 * time.Minute), Key: crashedState(now).Key, Action: ActionRestart, Result: "ok"})

	r.handle(context.Background(), crashedState(now))

	got := pub.all()
	if rest.count() != 0 {
		t.Fatalf("redémarrage appelé après abandon")
	}
	if len(got) != 1 || got[0].Severity != events.SeverityWarning || !strings.Contains(got[0].Message, "abandonnée") {
		t.Fatalf("événements=%+v, veut un repair warning « abandonnée »", got)
	}
}

func TestRepairWithoutPublisherDoesNotPanic(t *testing.T) {
	cfg := config.Config{RepairAfter: 10 * time.Minute, RepairMaxPerHour: 3}
	rest := &fakeRestarter{}
	r := NewRepairer(watch.NewStore(), NewHistory(100), rest, nil, cfg, "")
	r.now = func() time.Time { return time.Date(2026, 1, 1, 1, 0, 0, 0, time.UTC) }

	r.handle(context.Background(), crashedState(r.now()))
	if rest.count() != 1 {
		t.Fatalf("redémarrage=%d, veut 1", rest.count())
	}
}
