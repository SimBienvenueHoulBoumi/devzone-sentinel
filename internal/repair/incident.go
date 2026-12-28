package repair

import (
	"crypto/sha256"
	"encoding/hex"
	"sort"
	"time"

	"github.com/SimBienvenueHoulBoumi/devzone-sentinel/internal/events"
	"github.com/SimBienvenueHoulBoumi/devzone-sentinel/internal/watch"
)

const (
	// settleAfter : durée de bonne santé avant de tenir une cible pour rétablie. Pourquoi : un service qui plante en
	// boucle redevient sain quelques secondes à chaque relance.
	settleAfter = 2 * time.Minute
	// checkFor : délai laissé à une réparation ; au-delà, elle n'a pas suffi.
	checkFor = 15 * time.Minute
	// Panne générale : massFailures incidents commencés à moins de massWindow les uns des autres.
	massFailures = 4
	massWindow   = 5 * time.Minute
)

// AttemptState : où en est une réparation.
type AttemptState string

const (
	AttemptRunning     AttemptState = "running"
	AttemptRepaired    AttemptState = "repaired"
	AttemptNotRepaired AttemptState = "not_repaired"
	AttemptRefused     AttemptState = "refused"
)

// Attempt est la dernière réparation tentée pour un incident.
type Attempt struct {
	Action Action       `json:"action"`
	Author string       `json:"author"`
	At     time.Time    `json:"at"`
	State  AttemptState `json:"state"`
	Reason string       `json:"reason,omitempty"`
	// agentID : instruction signée confiée à l'agent ; vide quand la sentinelle a agi elle-même.
	agentID string
}

// incident va de la première panne d'une cible à settleAfter de bonne santé.
type incident struct {
	id           string
	state        watch.AppState
	cause        Cause
	startedAt    time.Time
	healthySince time.Time
	attempt      *Attempt
	// byHand : une action a déjà été acceptée à la main ; simulated et proposed : déjà signalés.
	byHand, simulated, proposed bool
}

func incidentID(key watch.AppKey, startedAt time.Time) string {
	sum := sha256.Sum256([]byte(key.Kind + "\n" + key.Namespace + "\n" + key.Name + "\n" + startedAt.UTC().Format(time.RFC3339Nano)))
	return hex.EncodeToString(sum[:12])
}

// attemptID relie une tentative à son entrée d'historique.
func attemptID(inc *incident, a *Attempt) string {
	return inc.id + "/" + string(a.Action) + "/" + a.Author
}

// subject nomme une cible dans les événements.
func subject(key watch.AppKey) string {
	switch key.Kind {
	case KindModule:
		return "module/" + key.Name
	case KindNode:
		return "node/" + key.Name
	}
	return key.Namespace + "/" + key.Name
}

// observe suit l'état d'une cible : ouvre, met à jour ou ferme son incident. Appelée sous r.mu.
func (r *Repairer) observe(s watch.AppState, cause Cause, now time.Time) *incident {
	inc := r.incidents[s.Key]
	if !s.Healthy {
		if inc == nil {
			start := s.Since
			if start.IsZero() || start.After(now) {
				start = now
			}
			inc = &incident{id: incidentID(s.Key, start), startedAt: start}
			r.incidents[s.Key] = inc
		}
		// Entre deux arrêts par manque de mémoire, Kubernetes ne montre parfois qu'un plantage : la cause reste.
		if inc.cause == CauseOutOfMemory && cause == CauseCrash {
			cause = CauseOutOfMemory
		}
		inc.state, inc.cause, inc.healthySince = s, cause, time.Time{}
		return inc
	}
	// Une raison sur un état sain : répliques manquantes depuis peu, ni en panne ni rétabli.
	if inc == nil {
		return nil
	}
	if s.Reason != "" {
		inc.healthySince = time.Time{}
		return inc
	}
	if inc.healthySince.IsZero() {
		inc.healthySince = now
	}
	if now.Sub(inc.healthySince) >= settleAfter {
		r.close(inc)
		return nil
	}
	return inc
}

// close termine un incident ; une réparation en cours a alors réussi. Appelée sous r.mu.
func (r *Repairer) close(inc *incident) {
	if a := inc.attempt; a != nil && a.State == AttemptRunning {
		a.State = AttemptRepaired
		r.history.setResult(attemptID(inc, a), string(AttemptRepaired))
		r.publish(inc.state.Key, events.SeverityInfo, "repaired by "+describe(a.Action)+" ("+a.Author+")")
	}
	delete(r.incidents, inc.state.Key)
}

// sorted renvoie les incidents, le plus ancien d'abord. Appelée sous r.mu.
func (r *Repairer) sorted() []*incident {
	out := make([]*incident, 0, len(r.incidents))
	for _, inc := range r.incidents {
		out = append(out, inc)
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].startedAt.Equal(out[j].startedAt) {
			return out[i].startedAt.Before(out[j].startedAt)
		}
		return out[i].id < out[j].id
	})
	return out
}

// massFailure : l'incident fait partie d'une panne de plusieurs charges tombées en même temps. Appelée sous r.mu.
func (r *Repairer) massFailure(inc *incident) bool {
	if inc.state.Key.Kind == KindNode {
		return false
	}
	n := 0
	for _, other := range r.incidents {
		gap := other.startedAt.Sub(inc.startedAt).Abs()
		if other.state.Key.Kind != KindNode && gap <= massWindow {
			n++
		}
	}
	return n >= massFailures
}
