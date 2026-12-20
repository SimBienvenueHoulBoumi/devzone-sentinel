package audit

import (
	"errors"
	"math"
	"time"
)

// Bornes de l'inventaire brut envoyé par un agent : elles limitent la mémoire et le temps de calcul.
const (
	maxInventoryNamespaces   = 1000
	maxInventoryDeployments  = 5000
	maxInventoryPods         = 5000
	maxInventoryContainers   = 20000
	maxInventoryIngresses    = 2000
	maxInventoryMetrics      = 20000
	maxInventoryEvents       = 5000
	maxInventoryFieldLen     = 1024
	maxInventoryImageLen     = 1024
	maxInventoryLimitLen     = 64
	maxInventoryPhaseLen     = 64
	maxInventoryTLSHostLen   = 253
	maxInventoryEventTextLen = 1024
)

// ErrInvalidInventory signale un inventaire illisible ou hors bornes.
var ErrInvalidInventory = errors.New("inventaire invalide")

// Inventory est l'inventaire brut d'un cluster, rapporté par l'agent et jugé non fiable.
// La plateforme valide les bornes, puis calcule elle-même les contrôles d'audit.
type Inventory struct {
	Namespaces  []string      `json:"namespaces"`
	Deployments []Deployment  `json:"deployments"`
	Pods        []Pod         `json:"pods"`
	Ingresses   []Ingress     `json:"ingresses"`
	Metrics     []Metric      `json:"metrics,omitempty"`
	Events      []EventRecord `json:"events,omitempty"`
}

// Deployment décrit l'état de santé d'un déploiement, sans ses Pods (portés par Pods).
type Deployment struct {
	Namespace     string `json:"namespace"`
	Name          string `json:"name"`
	Replicas      int32  `json:"replicas"`
	ReadyReplicas int32  `json:"readyReplicas"`
}

// Pod décrit un Pod et ses conteneurs. Le SecurityContext du Pod s'applique par défaut aux conteneurs.
type Pod struct {
	Namespace       string          `json:"namespace"`
	Name            string          `json:"name"`
	Phase           string          `json:"phase"`
	SecurityContext SecurityContext `json:"securityContext"`
	Containers      []Container     `json:"containers"`
}

// Container décrit un conteneur : image, contexte de sécurité effectif et limites de ressources.
type Container struct {
	Name            string          `json:"name"`
	Image           string          `json:"image"`
	SecurityContext SecurityContext `json:"securityContext"`
	Resources       Resources       `json:"resources"`
}

// SecurityContext ne reprend que les champs utiles aux contrôles d'exécution root.
// Des pointeurs distinguent « non renseigné » de false ou 0.
type SecurityContext struct {
	RunAsNonRoot *bool  `json:"runAsNonRoot,omitempty"`
	RunAsUser    *int64 `json:"runAsUser,omitempty"`
}

// Resources porte les limites de ressources du conteneur.
type Resources struct {
	Limits ResourceLimits `json:"limits"`
}

// ResourceLimits reprend les limites CPU et mémoire au format Kubernetes (ex. « 500m », « 256Mi »).
type ResourceLimits struct {
	CPU    string `json:"cpu"`
	Memory string `json:"memory"`
}

// Ingress décrit un Ingress et les hôtes de ses entrées TLS ; vide, aucune TLS n'est configurée.
type Ingress struct {
	Namespace string   `json:"namespace"`
	Name      string   `json:"name"`
	TLSHosts  []string `json:"tlsHosts,omitempty"`
}

// Metric est une mesure d'usage au format du tableau de bord (nœud ou Pod).
type Metric struct {
	Name    string  `json:"name"`
	Scope   string  `json:"scope"`
	Subject string  `json:"subject"`
	Unit    string  `json:"unit"`
	Value   float64 `json:"value"`
}

// EventRecord est un événement Kubernetes au format du journal d'activité de sentinel.
type EventRecord struct {
	Time     time.Time `json:"time"`
	Source   string    `json:"source"`
	Kind     string    `json:"kind"`
	Severity string    `json:"severity"`
	Subject  string    `json:"subject"`
	Message  string    `json:"message"`
}

// ValidateInventory borne chaque champ et chaque collection de l'inventaire.
// Pourquoi des limites : l'agent est authentifié mais ses données restent non fiables.
func ValidateInventory(inv Inventory) error {
	if len(inv.Namespaces) > maxInventoryNamespaces ||
		len(inv.Deployments) > maxInventoryDeployments ||
		len(inv.Pods) > maxInventoryPods ||
		len(inv.Ingresses) > maxInventoryIngresses ||
		len(inv.Metrics) > maxInventoryMetrics ||
		len(inv.Events) > maxInventoryEvents {
		return ErrInvalidInventory
	}
	for _, ns := range inv.Namespaces {
		if len(ns) == 0 || len(ns) > maxInventoryFieldLen {
			return ErrInvalidInventory
		}
	}
	for _, d := range inv.Deployments {
		if !validRequiredField(d.Namespace, maxInventoryFieldLen) || !validRequiredField(d.Name, maxInventoryFieldLen) {
			return ErrInvalidInventory
		}
		if d.Replicas < 0 || d.ReadyReplicas < 0 {
			return ErrInvalidInventory
		}
	}
	containers := 0
	for _, pod := range inv.Pods {
		if !validRequiredField(pod.Namespace, maxInventoryFieldLen) || !validRequiredField(pod.Name, maxInventoryFieldLen) {
			return ErrInvalidInventory
		}
		if len(pod.Phase) > maxInventoryPhaseLen || !validSecurityContext(pod.SecurityContext) {
			return ErrInvalidInventory
		}
		containers += len(pod.Containers)
		if containers > maxInventoryContainers {
			return ErrInvalidInventory
		}
		for _, c := range pod.Containers {
			if !validRequiredField(c.Name, maxInventoryFieldLen) || !validRequiredField(c.Image, maxInventoryImageLen) {
				return ErrInvalidInventory
			}
			if !validSecurityContext(c.SecurityContext) {
				return ErrInvalidInventory
			}
			if len(c.Resources.Limits.CPU) > maxInventoryLimitLen || len(c.Resources.Limits.Memory) > maxInventoryLimitLen {
				return ErrInvalidInventory
			}
		}
	}
	for _, ing := range inv.Ingresses {
		if !validRequiredField(ing.Namespace, maxInventoryFieldLen) || !validRequiredField(ing.Name, maxInventoryFieldLen) {
			return ErrInvalidInventory
		}
		if len(ing.TLSHosts) > 256 {
			return ErrInvalidInventory
		}
		for _, host := range ing.TLSHosts {
			if len(host) > maxInventoryTLSHostLen {
				return ErrInvalidInventory
			}
		}
	}
	for _, m := range inv.Metrics {
		if !validRequiredField(m.Name, maxInventoryFieldLen) || !validRequiredField(m.Scope, maxInventoryPhaseLen) ||
			!validRequiredField(m.Subject, maxInventoryFieldLen) || !validRequiredField(m.Unit, maxInventoryPhaseLen) {
			return ErrInvalidInventory
		}
		if math.IsNaN(m.Value) || math.IsInf(m.Value, 0) {
			return ErrInvalidInventory
		}
	}
	for _, e := range inv.Events {
		if len(e.Source) > maxInventoryFieldLen || len(e.Kind) > maxInventoryPhaseLen ||
			len(e.Severity) > maxInventoryPhaseLen || len(e.Subject) > maxInventoryFieldLen ||
			len(e.Message) > maxInventoryEventTextLen {
			return ErrInvalidInventory
		}
	}
	return nil
}

func validRequiredField(v string, maxLen int) bool {
	return len(v) > 0 && len(v) <= maxLen
}

func validSecurityContext(sc SecurityContext) bool {
	if sc.RunAsUser != nil && *sc.RunAsUser < 0 {
		return false
	}
	return true
}
