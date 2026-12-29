package clusters

import (
	"net/url"

	"github.com/SimBienvenueHoulBoumi/devzone-sentinel/internal/events"
)

// Bornes de l'état du socle, alignées sur le catalogue de l'agent (devzone-agent #29).
const (
	maxBaseModules = 32
	maxBaseError   = 512
	// maxModuleMessage : cause d'un module (200 caractères côté agent, accentués compris).
	maxModuleMessage = 1024
)

// Phases du bootstrap rapportées par l'agent.
var validPhases = map[string]bool{"": true, "installing": true, "applying": true, "done": true, "failed": true}

// Base est l'état du socle devzone rapporté dans chaque battement (#102) : opt-in du propriétaire
// du cluster, phase du bootstrap et état de chaque module déployé par Argo CD.
type Base struct {
	Allowed bool           `json:"allowed"`
	Phase   string         `json:"phase,omitempty"`
	Error   string         `json:"error,omitempty"`
	Modules []ModuleStatus `json:"modules"`
}

// ModuleStatus : synchronisation et santé de l'Application Argo CD d'un module.
type ModuleStatus struct {
	Name   string `json:"name"`
	Sync   string `json:"sync,omitempty"`
	Health string `json:"health,omitempty"`
	// Message : cause rapportée par l'agent pour un module qui n'est pas sain.
	Message string `json:"message,omitempty"`
	// URL : adresse publique du module (https, tirée de son Ingress par Argo CD) ; vide sans Ingress.
	URL string `json:"url,omitempty"`
	// Asleep : module en veille, arrêté à la demande d'un administrateur. CanSleep : il peut l'être.
	Asleep   bool `json:"asleep,omitempty"`
	CanSleep bool `json:"canSleep,omitempty"`
	// Removing : module en cours de retrait, ou dont les données s'effacent. Erasable : ses données peuvent être effacées.
	Removing bool `json:"removing,omitempty"`
	Erasable bool `json:"erasable,omitempty"`
	// Attention : l'agent ne peut pas remettre seul ce module en état ; Message dit pourquoi.
	Attention bool `json:"attention,omitempty"`
}

// maxModuleURL borne l'adresse d'un module, comme l'agent.
const maxModuleURL = 2048

// validModuleURL : vide, ou adresse https absolue avec un hôte, sans identifiants.
func validModuleURL(raw string) bool {
	if raw == "" {
		return true
	}
	if len(raw) > maxModuleURL {
		return false
	}
	u, err := url.Parse(raw)
	return err == nil && u.Scheme == "https" && u.Host != "" && u.User == nil
}

// validBase borne l'état du socle : phase inconnue, listes ou textes trop longs le rendent invalide.
func validBase(b *Base) bool {
	if b == nil {
		return true
	}
	if !validPhases[b.Phase] || len(b.Error) > maxBaseError || len(b.Modules) > maxBaseModules {
		return false
	}
	for _, m := range b.Modules {
		if m.Name == "" || len(m.Name) > maxProfileName || len(m.Sync) > maxFieldLen || len(m.Health) > maxFieldLen ||
			len(m.Message) > maxModuleMessage || !validModuleURL(m.URL) {
			return false
		}
	}
	return true
}

// serviceEvents ouvre une alerte pour chaque service que l'agent ne peut pas remettre en état seul, et la ferme quand
// il y parvient ou que le service est retiré. st retient les alertes déjà publiées pour ce cluster.
func serviceEvents(cluster string, st map[string]bool, b *Base) []events.Event {
	if b == nil {
		return nil
	}
	var out []events.Event
	now := map[string]bool{}
	for _, m := range b.Modules {
		if !m.Attention {
			continue
		}
		now[m.Name] = true
		if !st[m.Name] {
			st[m.Name] = true
			out = append(out, events.Event{Source: events.SourceAgent, Kind: events.KindAppUnhealthy,
				Severity: events.SeverityWarning, Subject: cluster + "/" + m.Name, Message: "service settings: " + m.Message})
		}
	}
	for name := range st {
		if !now[name] {
			delete(st, name)
			out = append(out, events.Event{Source: events.SourceAgent, Kind: events.KindAppRecovered,
				Severity: events.SeverityInfo, Subject: cluster + "/" + name, Message: "service settings back to normal"})
		}
	}
	return out
}
