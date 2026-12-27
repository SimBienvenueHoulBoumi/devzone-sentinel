package events

import "time"

// Source d'un événement émis par sentinel lui-même. Les sondes, elles, sont « probe:<nom> ».
const SourceSentinel = "sentinel"

// SourceConsole identifie les événements émis par la console lors d'un déploiement ou d'une suppression.
const SourceConsole = "console"

// SourceAgent identifie les événements émis à partir de la liaison d'un agent de cluster (connexion, injoignabilité).
const SourceAgent = "agent"

// probePrefix préfixe la source d'un événement envoyé par une sonde.
const probePrefix = "probe:"

// Kind décrit ce qui s'est passé. Les valeurs sont un contrat : le frontend et les sondes s'y réfèrent.
type Kind string

const (
	KindSaturationStart Kind = "saturation_start"
	KindSaturationEnd   Kind = "saturation_end"
	KindAppUnhealthy    Kind = "app_unhealthy"
	KindAppRecovered    Kind = "app_recovered"
	KindRepair          Kind = "repair"
	KindInfo            Kind = "info"
	// KindDeployment est émis par la console après un déploiement ou une suppression réussi.
	// Il n'est pas accepté par POST /api/events (ValidKind) : une sonde ne doit pas pouvoir se faire passer pour la console.
	KindDeployment Kind = "deployment"
	// KindSettings est émis par la console à chaque modification de réglage (champ modifié et auteur, jamais une valeur de secret).
	// Comme KindDeployment, il n'est pas accepté par POST /api/events.
	KindSettings Kind = "settings"
	// KindCluster couvre le registre des clusters : enregistrement, connexion et injoignabilité d'un agent.
	// Comme KindDeployment et KindSettings, il n'est pas accepté par POST /api/events.
	KindCluster Kind = "cluster"
	// Santé rapportée par l'agent (devzone-agent #217) : début et fin de pression d'un nœud (mémoire, disque, PID),
	// conteneur tué par manque de mémoire, pod évincé. Émis par la console seule, refusés par POST /api/events.
	KindNodePressureStart Kind = "node_pressure_start"
	KindNodePressureEnd   Kind = "node_pressure_end"
	KindOOMKill           Kind = "oom_kill"
	KindEviction          Kind = "eviction"
)

// Severity classe la gravité d'un événement pour l'affichage.
type Severity string

const (
	SeverityInfo     Severity = "info"
	SeverityWarning  Severity = "warning"
	SeverityCritical Severity = "critical"
)

// Event est un fait horodaté remonté au tableau de bord.
// Subject désigne la cible (nœud, application) ; Message reste court et lisible par un humain.
type Event struct {
	ID       string    `json:"id"`
	Time     time.Time `json:"time"`
	Source   string    `json:"source"`
	Kind     Kind      `json:"kind"`
	Severity Severity  `json:"severity"`
	Subject  string    `json:"subject"`
	Message  string    `json:"message"`
}

// Publisher est le point d'entrée des producteurs (watch, repair, saturation).
// Une interface permet aux tests de remplacer le bus par un faux qui enregistre les événements.
type Publisher interface {
	// Publish enregistre l'événement et renvoie la version stockée, avec son identifiant.
	Publish(e Event) Event
}

// ProbeSource renvoie la source d'un événement envoyé par la sonde name.
// Pourquoi une fonction : le préfixe ne doit être écrit qu'à un seul endroit.
func ProbeSource(name string) string {
	return probePrefix + name
}

// ValidKind indique si k fait partie des genres connus.
// Pourquoi valider : une valeur inconnue casserait l'affichage côté frontend.
func ValidKind(k Kind) bool {
	switch k {
	case KindSaturationStart, KindSaturationEnd, KindAppUnhealthy, KindAppRecovered, KindRepair, KindInfo:
		return true
	default:
		return false
	}
}

// ValidSeverity indique si s est une gravité connue.
func ValidSeverity(s Severity) bool {
	switch s {
	case SeverityInfo, SeverityWarning, SeverityCritical:
		return true
	default:
		return false
	}
}
