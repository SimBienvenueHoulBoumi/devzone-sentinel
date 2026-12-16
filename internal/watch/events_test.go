package watch

import (
	"sync"
	"testing"
	"time"

	"k8s.io/client-go/kubernetes/fake"

	"github.com/SimBienvenueHoulBoumi/devzone-sentinel/internal/events"
)

// recordPublisher garde les événements publiés, pour vérifier les transitions.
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

// newEventsWatcher crée un watcher sans informers actifs, branché sur un faux publisher.
// Pourquoi sans Run : les tests appellent apply directement, ce qui rend les transitions déterministes.
func newEventsWatcher(t *testing.T) (*Watcher, *Store, *recordPublisher) {
	t.Helper()
	store := NewStore()
	pub := &recordPublisher{}
	w := NewWatcher(fake.NewSimpleClientset(), store, 10*time.Minute).WithEvents(pub)
	return w, store, pub
}

// appState construit l'état d'une application de test.
func appState(name, reason string, healthy bool) AppState {
	return AppState{
		Key:     AppKey{Kind: KindDeployment, Namespace: "shop", Name: name},
		Healthy: healthy,
		Reason:  reason,
		Since:   time.Date(2026, 1, 1, 1, 0, 0, 0, time.UTC),
	}
}

func TestWatchPublishesUnhealthyThenRecovered(t *testing.T) {
	w, _, pub := newEventsWatcher(t)

	// Une application saine vue pour la première fois ne publie rien.
	w.apply(appState("api", "", true))
	if got := pub.all(); len(got) != 0 {
		t.Fatalf("application saine: événements=%+v, veut aucun", got)
	}

	// Passage en CrashLoopBackOff : erreur critique.
	w.apply(appState("api", ReasonCrashLoopBackOff, false))
	got := pub.all()
	if len(got) != 1 || got[0].Kind != events.KindAppUnhealthy || got[0].Severity != events.SeverityCritical {
		t.Fatalf("événements=%+v, veut app_unhealthy critical", got)
	}
	if got[0].Subject != "shop/api" || got[0].Source != events.SourceSentinel {
		t.Fatalf("sujet/source=%q/%q, veut shop/api et sentinel", got[0].Subject, got[0].Source)
	}

	// Retour à la normale : rétablissement.
	w.apply(appState("api", "", true))
	got = pub.all()
	if len(got) != 2 || got[1].Kind != events.KindAppRecovered || got[1].Severity != events.SeverityInfo {
		t.Fatalf("événements=%+v, veut app_recovered info en second", got)
	}
}

func TestWatchDoesNotRepublishSameErrorOrReasonChange(t *testing.T) {
	w, _, pub := newEventsWatcher(t)

	w.apply(appState("api", ReasonNotReady, false))
	// Même erreur répétée, puis changement de raison : une seule erreur déjà signalée.
	w.apply(appState("api", ReasonNotReady, false))
	w.apply(appState("api", ReasonCrashLoopBackOff, false))

	got := pub.all()
	if len(got) != 1 {
		t.Fatalf("événements=%d, veut 1 (pas de doublon ni de changement de raison): %+v", len(got), got)
	}
}

func TestWatchNotReadySeverityIsWarning(t *testing.T) {
	w, _, pub := newEventsWatcher(t)

	// Première observation déjà en erreur : signalée, avec une gravité proportionnée à la raison.
	w.apply(appState("worker", ReasonNotReady, false))
	got := pub.all()
	if len(got) != 1 || got[0].Severity != events.SeverityWarning || got[0].Kind != events.KindAppUnhealthy {
		t.Fatalf("événements=%+v, veut app_unhealthy warning", got)
	}
}

func TestWatchWithoutPublisherDoesNotPanic(t *testing.T) {
	store := NewStore()
	w := NewWatcher(fake.NewSimpleClientset(), store, 10*time.Minute)
	w.apply(appState("api", ReasonCrashLoopBackOff, false))
	if _, ok := store.Get(appState("api", "", false).Key); !ok {
		t.Fatalf("l'état doit être enregistré même sans bus")
	}
}
