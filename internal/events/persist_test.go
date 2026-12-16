package events

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestPersisterRoundTrip(t *testing.T) {
	dir := t.TempDir()

	first := newTestBus(10)
	for i := 0; i < 3; i++ {
		first.Publish(Event{Source: ProbeSource("nginx"), Kind: KindInfo, Severity: SeverityWarning, Subject: "web", Message: "m"})
	}
	if err := NewPersister(dir, first, nil).Save(); err != nil {
		t.Fatalf("Save: %v", err)
	}

	// Un redémarrage : un bus neuf recharge l'instantané.
	second := newTestBus(10)
	if err := NewPersister(dir, second, nil).Load(); err != nil {
		t.Fatalf("Load: %v", err)
	}
	got := second.Recent(10)
	if len(got) != 3 || got[0].ID != "3" || got[0].Source != "probe:nginx" || got[0].Subject != "web" {
		t.Fatalf("événements rechargés=%+v", got)
	}

	// La numérotation reprend après le plus grand identifiant rechargé : pas de réutilisation.
	next := second.Publish(testEvent("après redémarrage"))
	if next.ID != "4" {
		t.Fatalf("identifiant après rechargement=%s, veut 4", next.ID)
	}
}

func TestPersisterSaveIsVersionedJSON(t *testing.T) {
	dir := t.TempDir()
	bus := newTestBus(10)
	bus.Publish(testEvent("x"))
	if err := NewPersister(dir, bus, nil).Save(); err != nil {
		t.Fatalf("Save: %v", err)
	}

	raw, err := os.ReadFile(filepath.Join(dir, eventsFileName))
	if err != nil {
		t.Fatalf("lecture: %v", err)
	}
	var f struct {
		Version int `json:"version"`
		Events  []struct {
			ID string `json:"id"`
		} `json:"events"`
	}
	if err := json.Unmarshal(raw, &f); err != nil {
		t.Fatalf("JSON invalide: %v", err)
	}
	if f.Version != 1 || len(f.Events) != 1 || f.Events[0].ID != "1" {
		t.Fatalf("instantané=%s", raw)
	}
	// Le temporaire ne doit pas rester sur le volume après un renommage réussi.
	matches, _ := filepath.Glob(filepath.Join(dir, "*.tmp"))
	if len(matches) != 0 {
		t.Fatalf("fichiers temporaires restants: %v", matches)
	}
}

func TestPersisterLoadMissingFileIsNotAnError(t *testing.T) {
	bus := newTestBus(10)
	if err := NewPersister(t.TempDir(), bus, nil).Load(); err != nil {
		t.Fatalf("Load sans fichier: %v", err)
	}
	if n := len(bus.Recent(10)); n != 0 {
		t.Fatalf("événements=%d, veut 0", n)
	}
}

func TestPersisterRejectsUnknownVersion(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, eventsFileName), []byte(`{"version":99,"events":[]}`), 0o600); err != nil {
		t.Fatalf("écriture: %v", err)
	}
	if err := NewPersister(dir, newTestBus(10), nil).Load(); err == nil {
		t.Fatalf("Load devait refuser la version 99")
	}
}

func TestPersisterDisabledWithEmptyDir(t *testing.T) {
	bus := newTestBus(10)
	bus.Publish(testEvent("x"))
	p := NewPersister("", bus, nil)
	if p.Enabled() {
		t.Fatalf("Enabled()=true sans répertoire")
	}
	if err := p.Save(); err != nil {
		t.Fatalf("Save désactivé: %v", err)
	}
	if err := p.Load(); err != nil {
		t.Fatalf("Load désactivé: %v", err)
	}
}
