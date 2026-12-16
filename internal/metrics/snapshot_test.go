package metrics

import (
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// testLogger évite de polluer la sortie des tests.
func testLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelError}))
}

func TestSnapshotWriteThenReload(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	key := SeriesKey{Metric: MetricCPU, Scope: ScopeNode, Name: "n1", Unit: UnitPercent}

	first := NewStore(24*time.Hour, 30*time.Second)
	for i := 0; i < 3; i++ {
		first.Append(key, now.Add(time.Duration(i-3)*5*time.Minute), float64(10+i))
	}
	if err := NewPersister(dir, first, testLogger()).Save(); err != nil {
		t.Fatalf("Save: %v", err)
	}

	raw, err := os.ReadFile(filepath.Join(dir, snapshotFileName))
	if err != nil {
		t.Fatalf("lecture de l'instantané : %v", err)
	}
	if !strings.Contains(string(raw), `"version":1`) {
		t.Fatalf("version absente de l'instantané : %s", raw)
	}

	reloaded := NewStore(24*time.Hour, 30*time.Second)
	if err := NewPersister(dir, reloaded, testLogger()).Load(now); err != nil {
		t.Fatalf("Load: %v", err)
	}
	got := reloaded.Query(Query{Metric: MetricCPU, Scope: ScopeNode, Unit: UnitPercent, From: now.Add(-time.Hour), To: now})
	if len(got) != 1 || len(got[0].Points) != 3 {
		t.Fatalf("après rechargement : %+v, veut 3 points", got)
	}
	if got[0].Points[0].Value != 10 || got[0].Points[2].Value != 12 {
		t.Fatalf("valeurs rechargées = %v..%v, veut 10..12", got[0].Points[0].Value, got[0].Points[2].Value)
	}
}

func TestSnapshotDropsExpiredPointsOnLoad(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	key := SeriesKey{Metric: MetricMemory, Scope: ScopeNamespace, Name: "shop", Unit: UnitBytes}

	// Le magasin écrit peut contenir un point de deux jours : il doit être écarté au rechargement.
	first := NewStore(72*time.Hour, 30*time.Second)
	first.Append(key, now.Add(-48*time.Hour), 1)
	first.Append(key, now.Add(-time.Hour), 2)
	if err := NewPersister(dir, first, testLogger()).Save(); err != nil {
		t.Fatalf("Save: %v", err)
	}

	reloaded := NewStore(24*time.Hour, 30*time.Second)
	if err := NewPersister(dir, reloaded, testLogger()).Load(now); err != nil {
		t.Fatalf("Load: %v", err)
	}
	got := reloaded.Query(Query{Metric: MetricMemory, Scope: ScopeNamespace, Unit: UnitBytes, From: now.Add(-72 * time.Hour), To: now})
	if len(got) != 1 || len(got[0].Points) != 1 || got[0].Points[0].Value != 2 {
		t.Fatalf("points expirés non écartés : %+v", got)
	}
}

func TestSnapshotLeavesNoTemporaryFile(t *testing.T) {
	dir := t.TempDir()
	store := NewStore(time.Hour, time.Minute)
	store.Append(SeriesKey{Metric: MetricCPU, Scope: ScopeApp, Name: "ns/api", Unit: UnitMillicores}, time.Now(), 1)
	p := NewPersister(dir, store, testLogger())
	for i := 0; i < 2; i++ {
		if err := p.Save(); err != nil {
			t.Fatalf("Save #%d: %v", i, err)
		}
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("ReadDir: %v", err)
	}
	if len(entries) != 1 || entries[0].Name() != snapshotFileName {
		names := []string{}
		for _, e := range entries {
			names = append(names, e.Name())
		}
		t.Fatalf("fichiers présents = %v, veut seulement %s", names, snapshotFileName)
	}
}

func TestSnapshotRejectsUnknownVersion(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, snapshotFileName), []byte(`{"version":2,"series":[]}`), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	if err := NewPersister(dir, NewStore(time.Hour, time.Minute), testLogger()).Load(time.Now()); err == nil {
		t.Fatalf("Load avec version 2 : erreur attendue")
	}
}

func TestPersistenceDisabledWithEmptyDir(t *testing.T) {
	store := NewStore(time.Hour, time.Minute)
	store.Append(SeriesKey{Metric: MetricCPU, Scope: ScopeNode, Name: "n1", Unit: UnitPercent}, time.Now(), 1)
	p := NewPersister("", store, testLogger())
	if p.Enabled() {
		t.Fatalf("persistance active avec un dir vide")
	}
	if err := p.Save(); err != nil {
		t.Fatalf("Save désactivé : %v", err)
	}
	if err := p.Load(time.Now()); err != nil {
		t.Fatalf("Load désactivé : %v", err)
	}
}

func TestLoadMissingSnapshotIsNotAnError(t *testing.T) {
	p := NewPersister(t.TempDir(), NewStore(time.Hour, time.Minute), testLogger())
	if err := p.Load(time.Now()); err != nil {
		t.Fatalf("premier démarrage sans instantané : %v", err)
	}
}
