package saturation

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/SimBienvenueHoulBoumi/devzone-sentinel/internal/events"
	"github.com/SimBienvenueHoulBoumi/devzone-sentinel/internal/metrics"
)

// fakePublisher enregistre les événements publiés, pour les assertions.
type fakePublisher struct {
	mu     sync.Mutex
	events []events.Event
}

func (f *fakePublisher) Publish(e events.Event) events.Event {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.events = append(f.events, e)
	return e
}

func (f *fakePublisher) all() []events.Event {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]events.Event(nil), f.events...)
}

// detectorStart est le début de la surveillance dans les tests.
var detectorStart = time.Date(2026, 1, 1, 1, 0, 0, 0, time.UTC)

// newTestDetector crée un détecteur sur un magasin réel en mémoire, seuil 90 %, 3 mesures.
// L'horloge est figée au début de la surveillance plus une heure, pour que la fenêtre de lecture couvre les points de test.
func newTestDetector(t *testing.T) (*Detector, *metrics.Store, *fakePublisher) {
	t.Helper()
	store := metrics.NewStore(24*time.Hour, 30*time.Second)
	pub := &fakePublisher{}
	d := NewDetector(store, pub, 90, 3, 30*time.Second, detectorStart)
	d.now = func() time.Time { return detectorStart.Add(time.Hour) }
	return d, store, pub
}

// appendNode ajoute une mesure en pourcentage pour un nœud, à l'instant at.
func appendNode(store *metrics.Store, metric, node string, at time.Time, value float64) {
	store.Append(metrics.SeriesKey{Metric: metric, Scope: metrics.ScopeNode, Name: node, Unit: metrics.UnitPercent}, at, value)
}

func TestDetectorSaturationStartThenEnd(t *testing.T) {
	d, store, pub := newTestDetector(t)

	// Trois mesures consécutives au-dessus de 90 % : l'événement de début est émis à la troisième seulement.
	appendNode(store, metrics.MetricCPU, "n1", detectorStart.Add(1*time.Minute), 95)
	appendNode(store, metrics.MetricCPU, "n1", detectorStart.Add(2*time.Minute), 96)
	d.Check()
	if got := pub.all(); len(got) != 0 {
		t.Fatalf("deux mesures ne doivent pas suffire: %+v", got)
	}
	appendNode(store, metrics.MetricCPU, "n1", detectorStart.Add(3*time.Minute), 97)
	d.Check()

	got := pub.all()
	if len(got) != 1 || got[0].Kind != events.KindSaturationStart || got[0].Subject != "n1" || got[0].Severity != events.SeverityWarning {
		t.Fatalf("après 3 mesures: %+v, veut un saturation_start sur n1", got)
	}

	// Retour sous le seuil : l'événement de fin est émis.
	appendNode(store, metrics.MetricCPU, "n1", detectorStart.Add(4*time.Minute), 50)
	d.Check()

	got = pub.all()
	if len(got) != 2 || got[1].Kind != events.KindSaturationEnd || got[1].Subject != "n1" {
		t.Fatalf("après retour sous le seuil: %+v, veut un saturation_end en second", got)
	}
	if got[0].Source != events.SourceSentinel {
		t.Fatalf("source=%q, veut sentinel", got[0].Source)
	}
}

func TestDetectorNoEventWhenBelowSamples(t *testing.T) {
	d, store, pub := newTestDetector(t)

	// Deux mesures hautes puis une basse : la série est rompue, aucun événement.
	appendNode(store, metrics.MetricCPU, "n1", detectorStart.Add(1*time.Minute), 95)
	appendNode(store, metrics.MetricCPU, "n1", detectorStart.Add(2*time.Minute), 95)
	appendNode(store, metrics.MetricCPU, "n1", detectorStart.Add(3*time.Minute), 10)
	appendNode(store, metrics.MetricCPU, "n1", detectorStart.Add(4*time.Minute), 95)
	d.Check()

	if got := pub.all(); len(got) != 0 {
		t.Fatalf("pic isolé ou série rompue ne doit rien émettre: %+v", got)
	}
}

func TestDetectorDoesNotCountSampleTwice(t *testing.T) {
	d, store, pub := newTestDetector(t)

	appendNode(store, metrics.MetricCPU, "n1", detectorStart.Add(1*time.Minute), 95)
	appendNode(store, metrics.MetricCPU, "n1", detectorStart.Add(2*time.Minute), 95)
	// Relire les mêmes mesures ne doit pas les recompter.
	d.Check()
	d.Check()
	d.Check()
	if got := pub.all(); len(got) != 0 {
		t.Fatalf("mesures relues comptées deux fois: %+v", got)
	}

	appendNode(store, metrics.MetricCPU, "n1", detectorStart.Add(3*time.Minute), 95)
	d.Check()
	if got := pub.all(); len(got) != 1 || got[0].Kind != events.KindSaturationStart {
		t.Fatalf("après la troisième mesure distincte: %+v, veut saturation_start", got)
	}
}

func TestDetectorIgnoresSamplesBeforeStart(t *testing.T) {
	d, store, pub := newTestDetector(t)

	// Des mesures d'avant le démarrage (rechargées du disque) ne doivent pas déclencher d'événement.
	for i := 1; i <= 5; i++ {
		appendNode(store, metrics.MetricCPU, "n1", detectorStart.Add(-time.Duration(i)*time.Minute), 99)
	}
	d.Check()
	if got := pub.all(); len(got) != 0 {
		t.Fatalf("mesures antérieures au démarrage comptées: %+v", got)
	}
}

func TestDetectorMemoryIsTrackedSeparately(t *testing.T) {
	d, store, pub := newTestDetector(t)

	// Mémoire saturée, CPU normal : un événement, sur la mémoire seulement.
	for i := 1; i <= 3; i++ {
		at := detectorStart.Add(time.Duration(i) * time.Minute)
		appendNode(store, metrics.MetricMemory, "n2", at, 93)
		appendNode(store, metrics.MetricCPU, "n2", at, 20)
	}
	d.Check()

	got := pub.all()
	if len(got) != 1 || got[0].Kind != events.KindSaturationStart || got[0].Subject != "n2" {
		t.Fatalf("événements=%+v, veut un seul saturation_start sur n2", got)
	}
	if !strings.Contains(got[0].Message, "mémoire") {
		t.Fatalf("message=%q, veut la mention de la mémoire", got[0].Message)
	}
}

func TestDetectorRunStopsOnContextCancel(t *testing.T) {
	d, _, _ := newTestDetector(t)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		d.Run(ctx)
		close(done)
	}()
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatalf("Run ne s'arrête pas à l'annulation du contexte (fuite de goroutine)")
	}
}

func TestDetectorNoEndWithoutStart(t *testing.T) {
	d, store, pub := newTestDetector(t)

	appendNode(store, metrics.MetricCPU, "n1", detectorStart.Add(1*time.Minute), 20)
	d.Check()
	if got := pub.all(); len(got) != 0 {
		t.Fatalf("aucune saturation en cours, pas de fin à émettre: %+v", got)
	}
}
