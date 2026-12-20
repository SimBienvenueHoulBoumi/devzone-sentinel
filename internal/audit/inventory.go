package audit

import (
	"errors"
	"math"
	"time"
)

// Bounds of the raw inventory sent by an agent: they limit memory use and computation time.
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
	maxInventoryTLSHosts     = 256
	maxInventoryEventTextLen = 1024
)

// ErrInvalidInventory reports an unreadable or out-of-bounds inventory.
var ErrInvalidInventory = errors.New("invalid inventory")

// Inventory is the raw inventory of a cluster, reported by the agent and treated as untrusted.
// The platform validates bounds, then computes the audit checks itself.
type Inventory struct {
	Namespaces  []string      `json:"namespaces"`
	Deployments []Deployment  `json:"deployments"`
	Pods        []Pod         `json:"pods"`
	Ingresses   []Ingress     `json:"ingresses"`
	Metrics     []Metric      `json:"metrics,omitempty"`
	Events      []EventRecord `json:"events,omitempty"`
}

// Deployment describes the health of a deployment, without its Pods (carried by Pods).
type Deployment struct {
	Namespace     string `json:"namespace"`
	Name          string `json:"name"`
	Replicas      int32  `json:"replicas"`
	ReadyReplicas int32  `json:"readyReplicas"`
}

// Pod describes a Pod and its containers. The Pod SecurityContext applies to containers by default.
type Pod struct {
	Namespace       string          `json:"namespace"`
	Name            string          `json:"name"`
	Phase           string          `json:"phase"`
	SecurityContext SecurityContext `json:"securityContext"`
	Containers      []Container     `json:"containers"`
}

// Container describes a container: image, effective security context and resource limits.
type Container struct {
	Name            string          `json:"name"`
	Image           string          `json:"image"`
	SecurityContext SecurityContext `json:"securityContext"`
	Resources       Resources       `json:"resources"`
}

// SecurityContext keeps only the fields relevant to root-execution checks.
// Pointers distinguish "unset" from false or 0.
type SecurityContext struct {
	RunAsNonRoot *bool  `json:"runAsNonRoot,omitempty"`
	RunAsUser    *int64 `json:"runAsUser,omitempty"`
}

// Resources carries the container's resource limits.
type Resources struct {
	Limits ResourceLimits `json:"limits"`
}

// ResourceLimits carries CPU and memory limits in Kubernetes format (e.g. "500m", "256Mi").
type ResourceLimits struct {
	CPU    string `json:"cpu"`
	Memory string `json:"memory"`
}

// Ingress describes an Ingress and the hosts of its TLS entries; empty means no TLS is configured.
type Ingress struct {
	Namespace string   `json:"namespace"`
	Name      string   `json:"name"`
	TLSHosts  []string `json:"tlsHosts,omitempty"`
}

// Metric is a usage measurement in the dashboard format (node or Pod).
type Metric struct {
	Name    string  `json:"name"`
	Scope   string  `json:"scope"`
	Subject string  `json:"subject"`
	Unit    string  `json:"unit"`
	Value   float64 `json:"value"`
}

// EventRecord is a Kubernetes event in sentinel's activity log format.
type EventRecord struct {
	Time     time.Time `json:"time"`
	Source   string    `json:"source"`
	Kind     string    `json:"kind"`
	Severity string    `json:"severity"`
	Subject  string    `json:"subject"`
	Message  string    `json:"message"`
}

// ValidateInventory bounds every field and collection of the inventory.
// Why limits: the agent is authenticated but its data remains untrusted.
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
		if len(ing.TLSHosts) > maxInventoryTLSHosts {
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
