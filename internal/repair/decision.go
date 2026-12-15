package repair

// Action is the decision outcome.
type Action string

const (
	ActionNone    Action = "None"
	ActionRestart Action = "Restart"
	ActionGiveUp  Action = "GiveUp"
)

// Decision is the result of evaluating one application state.
type Decision struct {
	Action Action
	Reason string
}
