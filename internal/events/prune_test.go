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
		t.Fatalf("gardés = %v, attendu %v", g, want)
	}
	for i := range want {
		if g[i] != want[i] {
			t.Fatalf("gardés = %v, attendu %v", g, want)
		}
	}
}

func TestPrune_PaireResolueAncienne(t *testing.T) {
	evs := []Event{daysAgo(10, KindAppUnhealthy, "a/x"), daysAgo(8, KindAppRecovered, "a/x")}
	assertKept(t, Prune(evs, fixedNow, week))
}

func TestPrune_PaireResolueRecente(t *testing.T) {
	evs := []Event{daysAgo(10, KindAppUnhealthy, "a/x"), daysAgo(2, KindAppRecovered, "a/x")}
	assertKept(t, Prune(evs, fixedNow, week), "app_unhealthy:a/x", "app_recovered:a/x")
}

func TestPrune_AlerteOuverteJamaisRetiree(t *testing.T) {
	evs := []Event{daysAgo(400, KindAppUnhealthy, "a/x")}
	assertKept(t, Prune(evs, fixedNow, week), "app_unhealthy:a/x")
}

func TestPrune_AlerteRouverte(t *testing.T) {
	evs := []Event{
		daysAgo(20, KindAppUnhealthy, "a/x"),
		daysAgo(15, KindAppRecovered, "a/x"),
		daysAgo(12, KindAppUnhealthy, "a/x"),
	}
	assertKept(t, Prune(evs, fixedNow, week), "app_unhealthy:a/x")
}

func TestPrune_SujetsIndependants(t *testing.T) {
	evs := []Event{daysAgo(10, KindAppUnhealthy, "a/x"), daysAgo(8, KindAppRecovered, "b/y")}
	assertKept(t, Prune(evs, fixedNow, week), "app_unhealthy:a/x")
}

func TestPrune_IsolesSelonAge(t *testing.T) {
	evs := []Event{
		daysAgo(30, KindRepair, "a/x"),
		daysAgo(8, KindInfo, "probe"),
		daysAgo(1, KindDeployment, "app"),
	}
	assertKept(t, Prune(evs, fixedNow, week), "deployment:app")
}

func TestPrune_SaturationPaire(t *testing.T) {
	evs := []Event{daysAgo(9, KindSaturationStart, "node"), daysAgo(8, KindSaturationEnd, "node")}
	assertKept(t, Prune(evs, fixedNow, week))
}

func TestPrune_DelaiZero(t *testing.T) {
	evs := []Event{daysAgo(365, KindInfo, "vieux"), daysAgo(400, KindAppUnhealthy, "a/x")}
	assertKept(t, Prune(evs, fixedNow, 0), "info:vieux", "app_unhealthy:a/x")
}

func TestBusPrune(t *testing.T) {
	b := newTestBus(10)
	b.Publish(daysAgo(30, KindInfo, "vieux-1"))
	b.Publish(daysAgo(20, KindInfo, "vieux-2"))
	kept := b.Publish(daysAgo(1, KindInfo, "recent"))

	if n := b.Prune(week); n != 2 {
		t.Fatalf("Prune = %d, attendu 2", n)
	}
	recent := b.Recent(10)
	if len(recent) != 1 || recent[0].ID != kept.ID {
		t.Fatalf("Recent = %v, attendu seulement %s", kinds(recent), kept.ID)
	}
	// Les identifiants ne changent pas : une reprise depuis le dernier vu ne rejoue rien.
	replay, _, cancel := b.SubscribeFrom(kept.ID)
	defer cancel()
	if len(replay) != 0 {
		t.Fatalf("replay après %s = %v, attendu vide", kept.ID, kinds(replay))
	}
}
