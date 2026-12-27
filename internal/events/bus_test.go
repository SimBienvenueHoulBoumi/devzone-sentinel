package events

import (
	"testing"
	"time"
)

// fixedNow est l'instant utilisé pour horodater les événements de test.
var fixedNow = time.Date(2026, 1, 1, 1, 0, 0, 0, time.UTC)

// newTestBus crée un bus de capacité donnée dont l'horloge est figée.
func newTestBus(capacity int) *Bus {
	return NewBus(capacity, func() time.Time { return fixedNow })
}

// testEvent construit un événement minimal dont seul le message varie.
func testEvent(msg string) Event {
	return Event{Source: SourceSentinel, Kind: KindInfo, Severity: SeverityInfo, Subject: "s", Message: msg}
}

func TestBusRecentNewestFirstAndCapacity(t *testing.T) {
	b := newTestBus(3)
	for i := 1; i <= 5; i++ {
		b.Publish(testEvent(string(rune('a' + i - 1))))
	}

	got := b.Recent(10)
	if len(got) != 3 {
		t.Fatalf("len=%d, want 3 (capacity)", len(got))
	}
	// Les deux plus anciens (1 et 2) ont été écrasés ; le plus récent (5) vient en tête.
	wantIDs := []string{"5", "4", "3"}
	for i, id := range wantIDs {
		if got[i].ID != id {
			t.Fatalf("Recent[%d].ID=%q, want %q", i, got[i].ID, id)
		}
	}
}

func TestBusRecentRespectsLimit(t *testing.T) {
	b := newTestBus(10)
	for i := 0; i < 5; i++ {
		b.Publish(testEvent("x"))
	}
	if got := b.Recent(2); len(got) != 2 || got[0].ID != "5" {
		t.Fatalf("Recent(2)=%+v, want the two newest", got)
	}
	if got := b.Recent(0); got == nil || len(got) != 0 {
		t.Fatalf("Recent(0)=%+v, want a non-nil empty list", got)
	}
}

func TestBusPublishAssignsIDAndUTCTime(t *testing.T) {
	b := newTestBus(10)
	// Une date fournie avec un fuseau et des fractions de seconde est ramenée en UTC à la seconde.
	at := time.Date(2026, 1, 1, 3, 0, 0, 700_000_000, time.FixedZone("CET", 3600))
	got := b.Publish(Event{Source: "probe:nginx", Kind: KindInfo, Severity: SeverityWarning, Time: at, Message: "m"})

	if got.ID == "" {
		t.Fatalf("empty id")
	}
	if got.Time.Location() != time.UTC || !got.Time.Equal(time.Date(2026, 1, 1, 2, 0, 0, 0, time.UTC)) {
		t.Fatalf("time=%v, want 2026-01-01T02:00:00Z", got.Time)
	}
	// Sans date, l'horloge du bus est utilisée.
	if none := b.Publish(testEvent("without date")); !none.Time.Equal(fixedNow) {
		t.Fatalf("time=%v, want the bus clock %v", none.Time, fixedNow)
	}
}

func TestBusSubscribeReceivesLiveEvents(t *testing.T) {
	b := newTestBus(10)
	_, ch, cancel := b.SubscribeFrom("")
	defer cancel()

	b.Publish(testEvent("en direct"))
	select {
	case e := <-ch:
		if e.Message != "en direct" {
			t.Fatalf("message=%q", e.Message)
		}
	case <-time.After(time.Second):
		t.Fatalf("event not received")
	}
}

func TestBusSubscribeReplaysAfterLastID(t *testing.T) {
	b := newTestBus(10)
	for i := 0; i < 4; i++ {
		b.Publish(testEvent("ancien"))
	}

	replay, ch, cancel := b.SubscribeFrom("2")
	defer cancel()
	if len(replay) != 2 || replay[0].ID != "3" || replay[1].ID != "4" {
		t.Fatalf("replay=%+v, want the ids 3 and 4 in order", replay)
	}

	// Le flux continue à partir du replay, sans trou ni doublon.
	b.Publish(testEvent("nouveau"))
	select {
	case e := <-ch:
		if e.ID != "5" {
			t.Fatalf("first live event id=%s, want 5", e.ID)
		}
	case <-time.After(time.Second):
		t.Fatalf("live event not received")
	}
}

func TestBusSubscribeIgnoresInvalidLastID(t *testing.T) {
	b := newTestBus(10)
	b.Publish(testEvent("a"))
	for _, id := range []string{"", "abc", "-1"} {
		replay, _, cancel := b.SubscribeFrom(id)
		if len(replay) != 0 {
			t.Fatalf("Last-Event-ID=%q: replay=%+v, want empty", id, replay)
		}
		cancel()
	}
}

func TestBusCancelDetachesSubscriber(t *testing.T) {
	b := newTestBus(10)
	_, ch, cancel := b.SubscribeFrom("")
	if n := b.SubscriberCount(); n != 1 {
		t.Fatalf("subscribers=%d, want 1", n)
	}
	cancel()
	// Un second appel ne doit ni paniquer ni fermer deux fois le canal.
	cancel()

	if n := b.SubscriberCount(); n != 0 {
		t.Fatalf("subscribers=%d after cancellation, want 0", n)
	}
	if _, open := <-ch; open {
		t.Fatalf("the channel should be closed after cancellation")
	}
}

func TestBusDropsSlowSubscriberWithoutBlocking(t *testing.T) {
	b := newTestBus(1000)
	_, ch, cancel := b.SubscribeFrom("")
	defer cancel()

	// On publie plus que la file de l'abonné sans la lire : le producteur ne doit jamais bloquer.
	done := make(chan struct{})
	go func() {
		for i := 0; i < subscriberBuffer+10; i++ {
			b.Publish(testEvent("rafale"))
		}
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatalf("Publish blocked by a slow subscriber")
	}

	if n := b.SubscriberCount(); n != 0 {
		t.Fatalf("subscribers=%d, want 0 (slow subscriber dropped)", n)
	}
	// Le flux est terminé : le client reconnecté utilisera Last-Event-ID.
	drained := 0
	for range ch {
		drained++
	}
	if drained != subscriberBuffer {
		t.Fatalf("events received before the drop=%d, want %d", drained, subscriberBuffer)
	}
}
