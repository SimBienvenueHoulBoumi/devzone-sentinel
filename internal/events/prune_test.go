package events

import (
	"testing"
	"time"
)

// week est le délai par défaut du ménage.
const week = 7 * 24 * time.Hour

// daysAgo renvoie un événement du genre et du sujet donnés, daté de n jours avant fixedNow.
func daysAgo(n int, kind Kind, subject string) Event {
	return Event{Time: fixedNow.Add(-time.Duration(n) * 24 * time.Hour), Kind: kind, Subject: subject}
}

// kinds résume une liste d'événements par genre et sujet, pour des comparaisons lisibles.
func kinds(evs []Event) []string {
	out := make([]string, 0, len(evs))
	for _, e := range evs {
		out = append(out, string(e.Kind)+":"+e.Subject)
	}
	return out
}

func assertKept(t *testing.T, got []Event, want ...string) {
	t.Helper()
	g := kinds(got)
	if len(g) != len(want) {
		t.Fatalf("kept = %v, want %v", g, want)
	}
	for i := range want {
		if g[i] != want[i] {
			t.Fatalf("kept = %v, want %v", g, want)
		}
	}
}

func TestPruneResolvedPairOld(t *testing.T) {
	evs := []Event{daysAgo(10, KindAppUnhealthy, "a/x"), daysAgo(8, KindAppRecovered, "a/x")}
	assertKept(t, Prune(evs, fixedNow, week))
}

func TestPruneResolvedPairRecent(t *testing.T) {
	evs := []Event{daysAgo(10, KindAppUnhealthy, "a/x"), daysAgo(2, KindAppRecovered, "a/x")}
	assertKept(t, Prune(evs, fixedNow, week), "app_unhealthy:a/x", "app_recovered:a/x")
}

func TestPruneOpenAlertNeverRemoved(t *testing.T) {
	evs := []Event{daysAgo(400, KindAppUnhealthy, "a/x")}
	assertKept(t, Prune(evs, fixedNow, week), "app_unhealthy:a/x")
}

func TestPruneReopenedAlert(t *testing.T) {
	evs := []Event{
		daysAgo(20, KindAppUnhealthy, "a/x"),
		daysAgo(15, KindAppRecovered, "a/x"),
		daysAgo(12, KindAppUnhealthy, "a/x"),
	}
	assertKept(t, Prune(evs, fixedNow, week), "app_unhealthy:a/x")
}

func TestPruneIndependentSubjects(t *testing.T) {
	evs := []Event{daysAgo(10, KindAppUnhealthy, "a/x"), daysAgo(8, KindAppRecovered, "b/y")}
	assertKept(t, Prune(evs, fixedNow, week), "app_unhealthy:a/x")
}

func TestPruneStandaloneByAge(t *testing.T) {
	evs := []Event{
		daysAgo(30, KindRepair, "a/x"),
		daysAgo(8, KindInfo, "probe"),
		daysAgo(1, KindDeployment, "app"),
	}
	assertKept(t, Prune(evs, fixedNow, week), "deployment:app")
}

func TestPruneSaturationPair(t *testing.T) {
	evs := []Event{daysAgo(9, KindSaturationStart, "node"), daysAgo(8, KindSaturationEnd, "node")}
	assertKept(t, Prune(evs, fixedNow, week))
}

func TestPruneNodePressurePair(t *testing.T) {
	open := []Event{daysAgo(9, KindNodePressureStart, "lab-1/n1/MemoryPressure")}
	assertKept(t, Prune(open, fixedNow, week), "node_pressure_start:lab-1/n1/MemoryPressure")
	closed := append(open, daysAgo(8, KindNodePressureEnd, "lab-1/n1/MemoryPressure"))
	assertKept(t, Prune(closed, fixedNow, week))
}

func TestPruneZeroRetention(t *testing.T) {
	evs := []Event{daysAgo(365, KindInfo, "old"), daysAgo(400, KindAppUnhealthy, "a/x")}
	assertKept(t, Prune(evs, fixedNow, 0), "info:old", "app_unhealthy:a/x")
}

func TestBusPrune(t *testing.T) {
	b := newTestBus(10)
	b.Publish(daysAgo(30, KindInfo, "old-1"))
	b.Publish(daysAgo(20, KindInfo, "old-2"))
	kept := b.Publish(daysAgo(1, KindInfo, "recent"))

	if n := b.Prune(week); n != 2 {
		t.Fatalf("Prune = %d, want 2", n)
	}
	recent := b.Recent(10)
	if len(recent) != 1 || recent[0].ID != kept.ID {
		t.Fatalf("Recent = %v, want only %s", kinds(recent), kept.ID)
	}
	// Les identifiants ne changent pas : une reprise depuis le dernier vu ne rejoue rien.
	replay, _, cancel := b.SubscribeFrom(kept.ID)
	defer cancel()
	if len(replay) != 0 {
		t.Fatalf("replay after %s = %v, want empty", kept.ID, kinds(replay))
	}
}
