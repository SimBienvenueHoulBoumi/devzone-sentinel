package activity

import (
	"bytes"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/SimBienvenueHoulBoumi/devzone-sentinel/internal/events"
	"github.com/SimBienvenueHoulBoumi/devzone-sentinel/internal/repair"
)

// fixedNow est l'instant figé des tests du ménage.
var fixedNow = time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)

// newTestPruner crée un ménage branché sur un bus à horloge figée, avec un événement ancien et un récent.
func newTestPruner(t *testing.T, days int, save func() error) (*Pruner, *events.Bus, *repair.History, *bytes.Buffer) {
	t.Helper()
	bus := events.NewBus(10, func() time.Time { return fixedNow })
	bus.Publish(events.Event{Time: fixedNow.Add(-30 * 24 * time.Hour), Kind: events.KindInfo, Subject: "old"})
	bus.Publish(events.Event{Time: fixedNow.Add(-time.Hour), Kind: events.KindInfo, Subject: "recent"})
	history := repair.NewHistory(10)
	history.Add(repair.Entry{Time: fixedNow.Add(-30 * 24 * time.Hour), Action: repair.ActionRestart})
	logs := &bytes.Buffer{}
	p := NewPruner(bus, history, func() int { return days }, time.Hour, save, slog.New(slog.NewTextHandler(logs, nil)))
	p.now = func() time.Time { return fixedNow }
	return p, bus, history, logs
}

func TestPrunerOnceRemovesAndSaves(t *testing.T) {
	saves := 0
	p, bus, history, logs := newTestPruner(t, 7, func() error { saves++; return nil })

	if n := p.Once(); n != 1 {
		t.Fatalf("Once = %d, want 1", n)
	}
	if saves != 1 {
		t.Fatalf("save called %d times, want 1", saves)
	}
	if got := bus.Recent(10); len(got) != 1 || got[0].Subject != "recent" {
		t.Fatalf("bus = %+v, want only recent", got)
	}
	if len(history.Entries()) != 0 {
		t.Fatalf("history = %+v, want empty", history.Entries())
	}
	if !strings.Contains(logs.String(), "1 ") {
		t.Fatalf("log without the removed count: %s", logs.String())
	}
}

func TestPrunerOnceZeroRetentionKeepsAll(t *testing.T) {
	saves := 0
	p, bus, history, _ := newTestPruner(t, 0, func() error { saves++; return nil })

	if n := p.Once(); n != 0 || saves != 0 {
		t.Fatalf("Once = %d, saves = %d ; want 0 and 0", n, saves)
	}
	if len(bus.Recent(10)) != 2 || len(history.Entries()) != 1 {
		t.Fatal("nothing must be removed when retention is 0")
	}
}

func TestPrunerOnceSaveErrorIsLogged(t *testing.T) {
	p, _, _, logs := newTestPruner(t, 7, func() error { return errors.New("disk full") })

	if n := p.Once(); n != 1 {
		t.Fatalf("Once = %d, want 1", n)
	}
	if !strings.Contains(logs.String(), "disk full") {
		t.Fatalf("save error not logged: %s", logs.String())
	}
}
