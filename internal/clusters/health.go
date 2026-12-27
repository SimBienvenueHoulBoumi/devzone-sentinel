package clusters

import (
	"fmt"
	"time"

	"github.com/SimBienvenueHoulBoumi/devzone-sentinel/internal/events"
)

// Bornes de la santé rapportée, alignées sur internal/cluster/health.yaml de devzone-agent (maxItems, maxMessage).
const (
	maxHealthItems   = 32
	maxHealthMessage = 200
)

// Health : signaux de santé du cluster rapportés par l'agent (devzone-agent #217) ; nil pour un agent qui ne les
// rapporte pas.
type Health struct {
	Pressure  []NodePressure `json:"pressure"`
	OOMKills  []OOMKill      `json:"oomKills"`
	Evictions []Eviction     `json:"evictions"`
}

// NodePressure : un nœud et sa condition de pression.
type NodePressure struct {
	Node      string `json:"node"`
	Condition string `json:"condition"`
}

// OOMKill : arrêt d'un conteneur pour manque de mémoire, identifié par sa date.
type OOMKill struct {
	Namespace string    `json:"namespace"`
	Pod       string    `json:"pod"`
	Container string    `json:"container"`
	At        time.Time `json:"at"`
}

// Eviction : pod évincé par le kubelet, avec sa raison.
type Eviction struct {
	Namespace string    `json:"namespace"`
	Pod       string    `json:"pod"`
	At        time.Time `json:"at"`
	Message   string    `json:"message,omitempty"`
}

var validPressure = map[string]bool{"MemoryPressure": true, "DiskPressure": true, "PIDPressure": true}

// validHealth borne la santé : listes trop longues, noms trop longs ou condition inconnue la rendent invalide.
func validHealth(h *Health) bool {
	if h == nil {
		return true
	}
	if len(h.Pressure) > maxHealthItems || len(h.OOMKills) > maxHealthItems || len(h.Evictions) > maxHealthItems {
		return false
	}
	name := func(s string) bool { return s != "" && len(s) <= maxProfileName }
	for _, p := range h.Pressure {
		if !name(p.Node) || !validPressure[p.Condition] {
			return false
		}
	}
	for _, o := range h.OOMKills {
		if !name(o.Namespace) || !name(o.Pod) || !name(o.Container) {
			return false
		}
	}
	for _, e := range h.Evictions {
		if !name(e.Namespace) || !name(e.Pod) || len([]rune(e.Message)) > maxHealthMessage {
			return false
		}
	}
	return true
}

// healthState : ce qui a déjà été publié pour un cluster, pour ne publier chaque fait qu'une fois.
type healthState struct {
	pressure map[string]bool
	seen     map[string]bool
}

// healthEvents compare la santé reçue à l'état publié et renvoie les événements nouveaux. since borne le premier
// battement : un OOM ou une éviction plus ancien que le démarrage de la console n'est pas republié.
func healthEvents(cluster string, st *healthState, h *Health, since time.Time) []events.Event {
	if h == nil {
		return nil
	}
	first := st.seen == nil
	if first {
		st.pressure, st.seen = map[string]bool{}, map[string]bool{}
	}
	var out []events.Event
	now := map[string]bool{}
	for _, p := range h.Pressure {
		key := p.Node + "/" + p.Condition
		now[key] = true
		if !st.pressure[key] {
			out = append(out, events.Event{Source: events.SourceAgent, Kind: events.KindNodePressureStart,
				Severity: events.SeverityWarning, Subject: cluster + "/" + p.Node,
				Message: fmt.Sprintf("node %s: %s", p.Node, p.Condition)})
		}
	}
	for key := range st.pressure {
		if !now[key] {
			node, cond, _ := cut(key)
			out = append(out, events.Event{Source: events.SourceAgent, Kind: events.KindNodePressureEnd,
				Severity: events.SeverityInfo, Subject: cluster + "/" + node,
				Message: fmt.Sprintf("node %s: %s over", node, cond)})
		}
	}
	st.pressure = now
	seen := map[string]bool{}
	for _, o := range h.OOMKills {
		key := "oom/" + o.Namespace + "/" + o.Pod + "/" + o.Container + "/" + o.At.UTC().Format(time.RFC3339)
		seen[key] = true
		if !st.seen[key] && !(first && o.At.Before(since)) {
			out = append(out, events.Event{Source: events.SourceAgent, Kind: events.KindOOMKill,
				Severity: events.SeverityCritical, Subject: cluster + "/" + o.Namespace + "/" + o.Pod,
				Message: fmt.Sprintf("container %s killed: out of memory", o.Container)})
		}
	}
	for _, e := range h.Evictions {
		key := "evict/" + e.Namespace + "/" + e.Pod + "/" + e.At.UTC().Format(time.RFC3339)
		seen[key] = true
		if !st.seen[key] && !(first && e.At.Before(since)) {
			msg := "pod evicted"
			if e.Message != "" {
				msg += ": " + e.Message
			}
			out = append(out, events.Event{Source: events.SourceAgent, Kind: events.KindEviction,
				Severity: events.SeverityWarning, Subject: cluster + "/" + e.Namespace + "/" + e.Pod, Message: msg})
		}
	}
	// Pourquoi remplacer : un fait sorti de la fenêtre de l'agent ne reviendra pas, inutile de le garder.
	st.seen = seen
	return out
}

func cut(key string) (string, string, bool) {
	for i := len(key) - 1; i >= 0; i-- {
		if key[i] == '/' {
			return key[:i], key[i+1:], true
		}
	}
	return key, "", false
}
