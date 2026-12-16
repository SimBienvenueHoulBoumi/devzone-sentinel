// Package saturation détecte les nœuds saturés à partir des mesures du magasin de métriques.
package saturation

import (
	"context"
	"fmt"
	"time"

	"github.com/SimBienvenueHoulBoumi/devzone-sentinel/internal/events"
	"github.com/SimBienvenueHoulBoumi/devzone-sentinel/internal/metrics"
)

// horizon borne la fin de la lecture : une mesure ajoutée juste après la requête doit tout de même être vue.
// Pourquoi une borne lointaine plutôt que now : le collecteur horodate avant d'écrire, un point peut arriver « dans le passé ».
const horizon = 24 * time.Hour

// Source lit les séries de métriques (implémentée par metrics.Store).
type Source interface {
	Query(q metrics.Query) []metrics.Series
}

// stateKey identifie une mesure suivie : un nœud et une métrique (cpu ou memory).
// Pourquoi séparer les métriques : un CPU saturé et une mémoire saturée sont deux situations distinctes.
type stateKey struct {
	metric string
	node   string
}

// nodeState garde où en est une mesure suivie.
type nodeState struct {
	// over compte les mesures consécutives au-dessus du seuil.
	over int
	// saturated indique qu'un événement de début a été émis et que la fin n'est pas encore émise.
	saturated bool
	// last est l'horodatage de la dernière mesure traitée ; sert à ne jamais compter deux fois une mesure.
	last time.Time
}

// Detector émet saturation_start après SATURATION_SAMPLES mesures consécutives au-dessus du seuil,
// puis saturation_end au retour sous le seuil.
type Detector struct {
	src       Source
	pub       events.Publisher
	threshold float64
	samples   int
	interval  time.Duration
	now       func() time.Time
	// origin est le début de la surveillance : les mesures antérieures (dont celles rechargées du disque) sont ignorées.
	origin time.Time
	// cursors est, par métrique, le plus récent horodatage vu : borne de lecture qui avance avec les mesures.
	// Pourquoi par métrique : avancer pour la CPU ferait perdre à la mémoire ses mesures antérieures.
	cursors map[string]time.Time
	states  map[stateKey]*nodeState
}

// NewDetector crée un détecteur. start marque le début de la surveillance : seules les mesures postérieures comptent.
// Pourquoi start : au redémarrage, les mesures rechargées du disque ne doivent pas redéclencher d'anciens événements.
func NewDetector(src Source, pub events.Publisher, thresholdPercent float64, samples int, interval time.Duration, start time.Time) *Detector {
	if samples < 1 {
		samples = 1
	}
	return &Detector{
		src:       src,
		pub:       pub,
		threshold: thresholdPercent,
		samples:   samples,
		interval:  interval,
		now:       time.Now,
		origin:    start,
		cursors: map[string]time.Time{
			metrics.MetricCPU:    start,
			metrics.MetricMemory: start,
		},
		states: map[stateKey]*nodeState{},
	}
}

// Run vérifie les mesures à la cadence de collecte jusqu'à l'annulation de ctx.
// Pourquoi la même cadence que le collecteur : chaque cycle apporte au plus une mesure nouvelle par nœud.
func (d *Detector) Run(ctx context.Context) {
	if d.interval <= 0 {
		d.interval = metrics.DefaultInterval
	}
	ticker := time.NewTicker(d.interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			d.Check()
		}
	}
}

// Check lit les mesures nouvelles des nœuds (CPU et mémoire, en pourcentage) et met à jour les états.
// Pourquoi ne lire que le nouveau : relire la fenêtre entière compterait plusieurs fois la même mesure.
func (d *Detector) Check() {
	for _, metric := range []string{metrics.MetricCPU, metrics.MetricMemory} {
		series := d.src.Query(metrics.Query{
			Metric: metric,
			Scope:  metrics.ScopeNode,
			Unit:   metrics.UnitPercent,
			From:   d.cursors[metric],
			To:     d.now().Add(horizon),
		})
		for _, s := range series {
			d.observeSeries(metric, s)
		}
	}
}

// observeSeries traite les points nouveaux d'une série de nœud, dans l'ordre chronologique.
// Pourquoi l'ordre compte : « mesures consécutives » n'a de sens que si les mesures sont prises une à une dans le temps.
func (d *Detector) observeSeries(metric string, s metrics.Series) {
	key := stateKey{metric: metric, node: s.Key.Name}
	st := d.states[key]
	if st == nil {
		st = &nodeState{}
		d.states[key] = st
	}
	for _, p := range s.Points {
		if !p.Time.After(st.last) || !p.Time.After(d.origin) {
			continue
		}
		st.last = p.Time
		if p.Time.After(d.cursors[metric]) {
			d.cursors[metric] = p.Time
		}
		d.observe(metric, s.Key.Name, st, p.Value)
	}
}

// observe applique une mesure à l'état d'un nœud et publie la transition éventuelle.
// Pourquoi un compteur de mesures et non une moyenne : un pic isolé ne doit pas déclencher d'alerte.
func (d *Detector) observe(metric, node string, st *nodeState, value float64) {
	if value > d.threshold {
		st.over++
		if !st.saturated && st.over >= d.samples {
			st.saturated = true
			d.publish(events.KindSaturationStart, events.SeverityWarning, node, fmt.Sprintf(
				"%s du nœud au-dessus de %.0f %% pendant %d mesures consécutives (valeur actuelle %.1f %%)",
				label(metric), d.threshold, d.samples, value))
		}
		return
	}
	st.over = 0
	if st.saturated {
		st.saturated = false
		d.publish(events.KindSaturationEnd, events.SeverityInfo, node, fmt.Sprintf(
			"%s du nœud revenu sous %.0f %% (valeur actuelle %.1f %%)", label(metric), d.threshold, value))
	}
}

// publish envoie un événement de saturation au bus. Un bus absent ne fait rien.
func (d *Detector) publish(kind events.Kind, sev events.Severity, node, msg string) {
	if d.pub == nil {
		return
	}
	d.pub.Publish(events.Event{
		Source:   events.SourceSentinel,
		Kind:     kind,
		Severity: sev,
		Subject:  node,
		Message:  msg,
		Time:     d.now(),
	})
}

// label renvoie le nom lisible d'une métrique, pour les messages d'événement.
func label(metric string) string {
	if metric == metrics.MetricMemory {
		return "mémoire"
	}
	return "CPU"
}
