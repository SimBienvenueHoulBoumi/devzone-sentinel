// Package remote supervise les clusters où la console ne tourne pas, d'après ce que leur agent rapporte.
// Chaque cluster a les mêmes objets que celui de la console : états des applications, courbes, journal d'événements.
package remote

import (
	"errors"
	"math"

	"github.com/SimBienvenueHoulBoumi/devzone-sentinel/internal/watch"
)

// Bornes d'un rapport : elles tiennent la mémoire d'un cluster, quoi que dise son agent.
const (
	maxWorkloads = 2000
	maxNodes     = 200
	// maxApps : chaque application porte trois courbes de 24 h.
	maxApps = 300
	maxName = 253
)

// ErrInvalidReport signale un rapport hors bornes. Un agent est authentifié, ses données restent à vérifier.
var ErrInvalidReport = errors.New("invalid supervision report")

// Report est l'état d'un cluster à un instant, envoyé par son agent.
type Report struct {
	Workloads []Workload `json:"workloads"`
	Nodes     []Node     `json:"nodes"`
	Apps      []App      `json:"apps"`
}

// Workload est une charge : pods voulus et prêts, et la raison d'attente d'un conteneur en erreur.
type Workload struct {
	Kind        string `json:"kind"`
	Namespace   string `json:"namespace"`
	Name        string `json:"name"`
	Desired     int32  `json:"desired"`
	Ready       int32  `json:"ready"`
	Reason      string `json:"reason,omitempty"`
	OutOfMemory bool   `json:"outOfMemory,omitempty"`
}

// Node est l'usage d'une machine et ce qu'elle peut distribuer. CPU en millicores, mémoire en octets.
type Node struct {
	Name              string  `json:"name"`
	CPU               float64 `json:"cpu"`
	CPUAllocatable    float64 `json:"cpuAllocatable"`
	Memory            float64 `json:"memory"`
	MemoryAllocatable float64 `json:"memoryAllocatable"`
}

// App est l'usage d'une application, tous ses pods réunis. Measured : faux sans metrics-server, seule la mémoire
// déclarée est alors connue.
type App struct {
	Namespace     string  `json:"namespace"`
	Name          string  `json:"name"`
	CPU           float64 `json:"cpu"`
	Memory        float64 `json:"memory"`
	MemoryRequest float64 `json:"memoryRequest"`
	Measured      bool    `json:"measured"`
}

// Validate refuse un rapport hors bornes ou hors contrat.
func (r Report) Validate() error {
	if len(r.Workloads) > maxWorkloads || len(r.Nodes) > maxNodes || len(r.Apps) > maxApps {
		return ErrInvalidReport
	}
	for _, w := range r.Workloads {
		if !validName(w.Namespace) || !validName(w.Name) || w.Desired < 0 || w.Ready < 0 ||
			!validKind(w.Kind) || !validReason(w.Reason) {
			return ErrInvalidReport
		}
	}
	for _, n := range r.Nodes {
		if !validName(n.Name) || !validAmounts(n.CPU, n.CPUAllocatable, n.Memory, n.MemoryAllocatable) {
			return ErrInvalidReport
		}
	}
	for _, a := range r.Apps {
		if !validName(a.Namespace) || !validName(a.Name) || !validAmounts(a.CPU, a.Memory, a.MemoryRequest) {
			return ErrInvalidReport
		}
	}
	return nil
}

func validName(s string) bool { return s != "" && len(s) <= maxName }

func validKind(kind string) bool {
	return kind == watch.KindDeployment || kind == watch.KindStatefulSet || kind == watch.KindDaemonSet
}

func validReason(reason string) bool {
	switch reason {
	case "", watch.ReasonCrashLoopBackOff, watch.ReasonImagePullBackOff, watch.ReasonErrImagePull:
		return true
	}
	return false
}

func validAmounts(values ...float64) bool {
	for _, v := range values {
		if v < 0 || math.IsNaN(v) || math.IsInf(v, 0) {
			return false
		}
	}
	return true
}
