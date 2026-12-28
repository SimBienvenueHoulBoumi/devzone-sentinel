package repair

// Action is the decision outcome.
type Action string

const (
	ActionNone    Action = "None"
	ActionRestart Action = "Restart"
	ActionGiveUp  Action = "GiveUp"
	// ActionResync ramène un module à sa configuration par Argo CD.
	ActionResync Action = "Resync"
	// Actions soumises à l'accord d'un superadmin.
	ActionRollback    Action = "Rollback"
	ActionSetMemory   Action = "SetMemory"
	ActionCleanImages Action = "CleanImages"
)

// Decision is the result of evaluating one application state.
type Decision struct {
	Action Action
	Reason string
}
