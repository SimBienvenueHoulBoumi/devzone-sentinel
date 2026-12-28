package repair

import (
	"time"

	"github.com/SimBienvenueHoulBoumi/devzone-sentinel/internal/config"
	"github.com/SimBienvenueHoulBoumi/devzone-sentinel/internal/watch"
)

var excludedNamespaces = map[string]bool{
	"kube-system":     true,
	"kube-public":     true,
	"kube-node-lease": true,
	"argocd":          true,
}

// Decide returns the repair action for an app state. It is pure.
func Decide(s watch.AppState, h *History, now time.Time, cfg config.Config, ownNamespace string) Decision {
	if isExcluded(s, ownNamespace) {
		return Decision{Action: ActionNone, Reason: "excluded"}
	}
	if s.Healthy {
		return Decision{Action: ActionNone, Reason: "healthy"}
	}
	if now.Sub(s.Since) < cfg.RepairAfter {
		return Decision{Action: ActionNone, Reason: "error_too_recent"}
	}

	// Quota: max repairs per hour (sliding window).
	if h.CountSince(s.Key, now.Add(-1*time.Hour)) >= cfg.RepairMaxPerHour {
		if h.HasGiveUpSince(s.Key, s.Since) {
			return Decision{Action: ActionNone, Reason: "already_given_up"}
		}
		return Decision{Action: ActionGiveUp, Reason: "quota_exceeded"}
	}

	return Decision{Action: ActionRestart, Reason: s.Reason}
}

func isExcluded(s watch.AppState, ownNamespace string) bool {
	if excludedNamespaces[s.Key.Namespace] {
		return true
	}
	if ownNamespace != "" && s.Key.Namespace == ownNamespace {
		return true
	}
	if alertOnly(s) {
		return true
	}
	return false
}

// alertOnly : cibles jamais touchées, même à la demande (composants du cluster, bases de données, exclusions).
func alertOnly(s watch.AppState) bool {
	if excludedNamespaces[s.Key.Namespace] || s.Key.Kind == watch.KindDaemonSet {
		return true
	}
	if s.PodLabels["cnpg.io/cluster"] != "" {
		return true
	}
	if s.Annotations["devzone.sentinel/database"] == "true" {
		return true
	}
	if s.Annotations["devzone.sentinel/repair"] == "false" {
		return true
	}
	return false
}
