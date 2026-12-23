package clusters

// Bornes de l'état du socle, alignées sur le catalogue de l'agent (devzone-agent #29).
const (
	maxBaseModules = 32
	maxBaseError   = 512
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
		if m.Name == "" || len(m.Name) > maxProfileName || len(m.Sync) > maxFieldLen || len(m.Health) > maxFieldLen {
			return false
		}
	}
	return true
}
