package audit

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/SimBienvenueHoulBoumi/devzone-sentinel/internal/clusters"
	"github.com/SimBienvenueHoulBoumi/devzone-sentinel/internal/repair"
)

// repairAnswerTimeout borne l'attente de la réponse de l'agent (il vérifie la cible en 15 s au plus).
const repairAnswerTimeout = 20 * time.Second

// LocalAgent confie les réparations à l'agent du cluster qui héberge la console.
type LocalAgent struct {
	svc      *Service
	registry *clusters.Registry
	name     string
}

// NewLocalAgent renvoie l'agent du cluster nommé name.
func NewLocalAgent(svc *Service, registry *clusters.Registry, name string) *LocalAgent {
	return &LocalAgent{svc: svc, registry: registry, name: name}
}

// State traduit le dernier message de vie de l'agent.
func (a *LocalAgent) State(ctx context.Context) (repair.AgentState, error) {
	view, info, ok, err := a.registry.Find(ctx, a.name)
	if err != nil || !ok || view.Status != clusters.StatusConnected || !a.svc.Enabled() {
		return repair.AgentState{}, err
	}
	st := repair.AgentState{Connected: true, Kinds: info.RepairKinds}
	if info.Base != nil {
		st.Allowed = info.Base.Allowed
		st.Installing = info.Base.Phase == "installing" || info.Base.Phase == "applying"
		for _, m := range info.Base.Modules {
			st.Modules = append(st.Modules, repair.Module{Name: m.Name, Sync: m.Sync})
		}
	}
	for _, n := range info.Nodes {
		if !n.Ready {
			st.NodesNotReady = append(st.NodesNotReady, n.Name)
		}
	}
	if info.Health != nil {
		for _, p := range info.Health.Pressure {
			if p.Condition == "DiskPressure" {
				st.DisksFull = append(st.DisksFull, p.Node)
			}
		}
	}
	for _, r := range info.Repairs {
		st.Repairs = append(st.Repairs, repair.AgentRepair{ID: r.ID, State: repair.AttemptState(r.State), Reason: r.Reason})
	}
	return st, nil
}

// Repair envoie l'instruction signée et attend la réponse de l'agent.
func (a *LocalAgent) Repair(ctx context.Context, params, author string) (string, error) {
	view, _, ok, err := a.registry.Find(ctx, a.name)
	if err != nil {
		return "", err
	}
	if !ok {
		return "", ErrClusterNotFound
	}
	id, err := a.svc.RequestRepair(ctx, view, author, params)
	// Lien coupé entre-temps : rien n'est parti, l'action sera retentée.
	if errors.Is(err, ErrNotConnected) {
		return "", repair.ErrBusy
	}
	return id, err
}

// RequestRepair demande une réparation à l'agent du cluster et attend sa réponse (devzone-agent #233).
func (s *Service) RequestRepair(ctx context.Context, view clusters.View, actor, params string) (string, error) {
	if !s.Enabled() {
		return "", ErrUnavailable
	}
	ins, err := s.send(ctx, view, actor, ActionRepair, params)
	if err != nil {
		return "", err
	}
	answer := s.repairAnswer(ins.Nonce)
	defer func() {
		s.mu.Lock()
		delete(s.repairs, ins.Nonce)
		s.mu.Unlock()
	}()
	ctx, cancel := context.WithTimeout(ctx, repairAnswerTimeout)
	defer cancel()
	select {
	case <-ctx.Done():
		return ins.ID, repair.ErrNoAnswer
	case msg := <-answer:
		switch {
		case msg.Accepted:
			return ins.ID, nil
		case msg.Error == "busy":
			return "", repair.ErrBusy
		case msg.Error == "invalid_target":
			return "", repair.ErrInvalidTarget
		case msg.Error == repair.UnavailableNoPreviousVersion, msg.Error == repair.UnavailableNoMemoryLimit,
			msg.Error == repair.UnavailableLimitReached:
			return "", &repair.UnavailableError{Reason: msg.Error}
		default:
			return "", fmt.Errorf("refused by the agent: %s", msg.Error)
		}
	}
}

// repairAnswer renvoie le canal de la réponse à nonce, créé par le premier des deux qui le demande : l'agent peut
// répondre avant que la demande ne commence à attendre.
func (s *Service) repairAnswer(nonce string) chan agentAnswer {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.repairAnswerLocked(nonce)
}

func (s *Service) repairAnswerLocked(nonce string) chan agentAnswer {
	ch, ok := s.repairs[nonce]
	if !ok {
		ch = make(chan agentAnswer, 1)
		s.repairs[nonce] = ch
	}
	return ch
}

// HandleRepair remet la réponse {type:"repair", nonce, accepted, error} de l'agent à la demande qui l'attend.
// Une réponse trop tardive est ignorée : l'issue suit dans les messages de vie.
func (s *Service) HandleRepair(clusterID string, data []byte) error {
	if !s.Enabled() {
		return ErrUnavailable
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	msg, err := s.consumeAnswer(clusterID, RepairType, ActionRepair, data)
	if errors.Is(err, ErrExpiredInstruction) {
		return nil
	}
	if err != nil {
		return err
	}
	s.repairAnswerLocked(msg.Nonce) <- msg
	return nil
}
