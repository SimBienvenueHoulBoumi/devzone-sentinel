package repair

import (
	"context"
	"testing"
	"time"

	"github.com/SimBienvenueHoulBoumi/devzone-sentinel/internal/config"
	"github.com/SimBienvenueHoulBoumi/devzone-sentinel/internal/watch"
)

// TestRepairerDryRunBasculeAChaud vérifie que SetDryRun change la décision suivante, sans reconstruire le réparateur.
func TestRepairerDryRunBasculeAChaud(t *testing.T) {
	store := watch.NewStore()
	h := NewHistory(100)
	rest := &fakeRestarter{}
	cfg := config.Config{RepairAfter: 10 * time.Minute, RepairMaxPerHour: 3, DryRun: true}
	r := NewRepairer(store, h, rest, &fakeRecorder{}, cfg, "")
	now := time.Date(2026, 1, 1, 1, 0, 0, 0, time.UTC)
	r.now = func() time.Time { return now }
	s := watch.AppState{Key: watch.AppKey{Kind: watch.KindDeployment, Namespace: "ns", Name: "app"}, Healthy: false, Reason: watch.ReasonNotReady, Since: now.Add(-15 * time.Minute)}

	if !r.DryRun() {
		t.Fatal("le mode initial doit être dry-run")
	}
	r.handle(context.Background(), s)
	if rest.count() != 0 {
		t.Fatal("redémarrage en dry-run")
	}

	// Bascule en mode actif : la décision suivante redémarre réellement.
	r.SetDryRun(false)
	if r.DryRun() {
		t.Fatal("SetDryRun(false) sans effet")
	}
	s.Key.Name = "app2"
	r.handle(context.Background(), s)
	if rest.count() != 1 {
		t.Fatalf("redémarrages = %d, attendu 1 après bascule en mode actif", rest.count())
	}

	// Retour en dry-run : plus aucun redémarrage.
	r.SetDryRun(true)
	s.Key.Name = "app3"
	r.handle(context.Background(), s)
	if rest.count() != 1 {
		t.Fatalf("redémarrages = %d, attendu toujours 1 après retour en dry-run", rest.count())
	}
}
