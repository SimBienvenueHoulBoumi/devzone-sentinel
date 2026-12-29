package repair

import (
	"context"
	"errors"
	"time"
)

// Refus d'une action demandée à la main.
var (
	// ErrExpired : l'incident est terminé, ou n'a jamais existé.
	ErrExpired = errors.New("incident over")
	// ErrAlreadyApplied : l'action a déjà été demandée pour cet incident, ou une autre est en cours.
	ErrAlreadyApplied = errors.New("already applied")
	// ErrOff : toutes les actions sont arrêtées.
	ErrOff = errors.New("repairs are off")
	// ErrAlertOnly : cible jamais touchée.
	ErrAlertOnly = errors.New("alert only")
)

// Qui décide de l'action d'un incident.
const (
	DecisionAutomatic = "automatic"
	DecisionApproval  = "approval"
	DecisionAlertOnly = "alert_only"
)

// Problem est un incident en cours, tel que la console l'affiche.
type Problem struct {
	ID        string    `json:"id"`
	Kind      string    `json:"kind"`
	Namespace string    `json:"namespace,omitempty"`
	Name      string    `json:"name"`
	Cause     Cause     `json:"cause"`
	Reason    string    `json:"reason"`
	StartedAt time.Time `json:"startedAt"`
	// Recovering : la cible répond de nouveau, l'incident se termine si cela dure.
	Recovering bool `json:"recovering"`
	// Action : vide quand seule l'alerte est possible.
	Action   Action `json:"action,omitempty"`
	Decision string `json:"decision"`
	// Held : pourquoi l'action automatique attend (panne générale, identité en panne).
	Held string `json:"held,omitempty"`
	// Unavailable : pourquoi l'action ne peut pas être exécutée.
	Unavailable string   `json:"unavailable,omitempty"`
	Attempt     *Attempt `json:"attempt,omitempty"`
}

// Status est l'état des réparations.
type Status struct {
	Mode           Mode            `json:"mode"`
	AgentConnected bool            `json:"agentConnected"`
	GeneralFailure *GeneralFailure `json:"generalFailure"`
	Problems       []Problem       `json:"problems"`
}

// Status décrit les incidents en cours, le plus ancien d'abord.
func (r *Repairer) Status(ctx context.Context) Status {
	st := r.agentState(ctx)
	r.mu.Lock()
	out := Status{Mode: r.mode, AgentConnected: st.Connected, Problems: []Problem{}}
	if r.failure != nil {
		f := *r.failure
		out.GeneralFailure = &f
	}
	incidents := r.sorted()
	keys := make([]*incident, 0, len(incidents))
	for _, inc := range incidents {
		key, p := inc.state.Key, r.planFor(inc.cause, inc.state.Key)
		pb := Problem{ID: inc.id, Kind: key.Kind, Namespace: key.Namespace, Name: key.Name, Cause: inc.cause, Reason: inc.state.Reason,
			StartedAt: inc.startedAt.UTC(), Recovering: !inc.healthySince.IsZero(), Action: p.action, Decision: DecisionApproval}
		switch {
		case alertOnly(inc.state) || p.action == "":
			pb.Action, pb.Decision = "", DecisionAlertOnly
		case p.automatic && !isExcluded(inc.state, r.ownNamespace):
			pb.Decision, pb.Held = DecisionAutomatic, r.held(inc)
		}
		if inc.attempt != nil {
			a := *inc.attempt
			pb.Attempt = &a
		}
		out.Problems = append(out.Problems, pb)
		keys = append(keys, inc)
	}
	r.mu.Unlock()
	// Hors du verrou : la question des droits passe par l'API de Kubernetes.
	ctx, cancel := context.WithTimeout(ctx, r.readFor)
	defer cancel()
	for i, inc := range keys {
		if out.Problems[i].Action != "" {
			out.Problems[i].Unavailable = r.unavailable(ctx, st, out.Problems[i].Action, inc.state.Key)
		}
	}
	return out
}

// Apply lance l'action d'un incident, acceptée par un superadmin ; une seule fois par incident.
func (r *Repairer) Apply(ctx context.Context, id, author string) error {
	st := r.agentState(ctx)
	r.mu.Lock()
	var inc *incident
	for _, candidate := range r.incidents {
		if candidate.id == id {
			inc = candidate
		}
	}
	switch {
	case r.mode == ModeOff:
		r.mu.Unlock()
		return ErrOff
	case inc == nil || !inc.healthySince.IsZero():
		r.mu.Unlock()
		return ErrExpired
	case alertOnly(inc.state) || r.planFor(inc.cause, inc.state.Key).action == "":
		r.mu.Unlock()
		return ErrAlertOnly
	}
	key, action := inc.state.Key, r.planFor(inc.cause, inc.state.Key).action
	r.mu.Unlock()
	if reason := r.unavailable(ctx, st, action, key); reason != "" {
		return &UnavailableError{Reason: reason}
	}
	return r.start(ctx, inc, action, author, st)
}
