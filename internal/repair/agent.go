package repair

import (
	"context"
	"errors"
	"slices"

	"github.com/SimBienvenueHoulBoumi/devzone-sentinel/internal/watch"
)

// Refus et échecs d'une réparation confiée à l'agent.
var (
	// ErrBusy : la cible, l'agent ou une installation est occupé ; à retenter plus tard.
	ErrBusy = errors.New("busy")
	// ErrInvalidTarget : l'agent n'a pas installé cette cible.
	ErrInvalidTarget = errors.New("not installed by devzone")
	// ErrNoAnswer : l'instruction est partie, sans réponse à temps ; seul l'état du cluster dira si elle a agi.
	ErrNoAnswer = errors.New("no answer from the agent")
)

// AgentRepair est le résultat d'une réparation, rapporté par l'agent.
type AgentRepair struct {
	ID     string
	State  AttemptState
	Reason string
}

// Module est l'état d'un module du cluster de la console.
type Module struct {
	Name, Sync string
}

// AgentState est ce que l'agent du cluster de la console sait faire et observe.
type AgentState struct {
	Connected bool
	// Allowed : le propriétaire du cluster accepte que l'agent agisse.
	Allowed bool
	// Kinds : réparations annoncées par l'agent ; vide pour un agent trop ancien.
	Kinds []string
	// Installing : une installation de modules est en cours.
	Installing    bool
	Modules       []Module
	NodesNotReady []string
	DisksFull     []string
	Repairs       []AgentRepair
}

// Agent agit sur le cluster qui héberge la console.
type Agent interface {
	State(ctx context.Context) (AgentState, error)
	// Repair envoie l'instruction signée et attend la réponse ; elle renvoie l'identifiant de l'instruction.
	Repair(ctx context.Context, params, author string) (id string, err error)
}

// agentKinds : nom de chaque action dans le contrat de l'agent.
var agentKinds = map[Action]string{
	ActionRestart: "restart", ActionResync: "resync", ActionRollback: "rollback",
	ActionSetMemory: "set-memory", ActionCleanImages: "clean-images",
}

// Raisons d'une action indisponible, traduites par la console.
const (
	UnavailableDisconnected = "agent_disconnected"
	UnavailableNotAllowed   = "agent_not_allowed"
	UnavailableTooOld       = "agent_too_old"
	UnavailableNotInstalled = "not_installed_by_devzone"
	// UnavailableNotYet : action proposée, pas encore réalisable par cette version de devzone.
	UnavailableNotYet = "not_supported_yet"
)

// unavailable dit pourquoi l'agent ne peut pas exécuter l'action ; vide s'il le peut.
func (s AgentState) unavailable(a Action) string {
	switch {
	case a != ActionRestart && a != ActionResync:
		return UnavailableNotYet
	case !s.Connected:
		return UnavailableDisconnected
	case !s.Allowed:
		return UnavailableNotAllowed
	case !slices.Contains(s.Kinds, agentKinds[a]):
		return UnavailableTooOld
	}
	return ""
}

// params écrit les paramètres signés d'une réparation (contrat « repair » de devzone-agent).
func params(a Action, key watch.AppKey) string {
	if a == ActionResync {
		return "kind=resync;module=" + key.Name
	}
	return "kind=restart;namespace=" + key.Namespace + ";workload=" + key.Kind + "/" + key.Name
}

// describe nomme une action dans les événements.
func describe(a Action) string {
	return map[Action]string{
		ActionRestart: "a restart", ActionResync: "a resync", ActionRollback: "a return to the previous version",
		ActionSetMemory: "a new memory limit", ActionCleanImages: "a cleanup of unused images",
	}[a]
}
