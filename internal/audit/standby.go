package audit

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/SimBienvenueHoulBoumi/devzone-sentinel/internal/events"
)

const (
	// ActionStandby asks the agent to put one module to sleep or to wake it up (devzone-agent #253).
	ActionStandby = "standby"
	// StandbyType is the type of the agent's answer to a standby instruction.
	StandbyType = "standby"
)

// ErrStandbyUnsupported : ce module ne peut pas être mis en veille, ou l'agent est trop ancien pour le faire.
var ErrStandbyUnsupported = errors.New("module cannot sleep on this cluster")

// StandbyRequest est la dernière mise en veille (ou le dernier réveil) demandée pour un cluster, et la réponse de son agent.
type StandbyRequest struct {
	Module      string    `json:"module"`
	Asleep      bool      `json:"asleep"`
	Actor       string    `json:"actor"`
	RequestedAt time.Time `json:"requestedAt"`
	Answered    bool      `json:"answered"`
	Accepted    bool      `json:"accepted"`
	Error       string    `json:"error,omitempty"`
	nonce       string
}

// RequestStandby demande à l'agent connecté de mettre un module en veille ou de le réveiller.
// Refus avant envoi : module hors catalogue, opt-in absent, module absent du socle ou qui ne peut pas dormir.
func (s *Service) RequestStandby(ctx context.Context, clusterID, actor, name string, asleep bool) (Instruction, error) {
	if !s.Enabled() {
		return Instruction{}, ErrUnavailable
	}
	view, err := s.clusterView(ctx, clusterID)
	if err != nil {
		return Instruction{}, err
	}
	if !inCatalog(view.Base.CatalogOrLegacy(), name) {
		return Instruction{}, ErrUnknownModule
	}
	if view.Base == nil || !view.Base.Allowed {
		return Instruction{}, ErrBootstrapForbidden
	}
	installed, canSleep := false, false
	for _, m := range view.Base.Modules {
		if m.Name == name {
			installed, canSleep = true, m.CanSleep
		}
	}
	if !installed {
		return Instruction{}, ErrModuleNotInstalled
	}
	if !canSleep {
		return Instruction{}, ErrStandbyUnsupported
	}
	state := "awake"
	if asleep {
		state = "asleep"
	}
	ins, err := s.send(ctx, view, actor, ActionStandby, "module="+name+";state="+state)
	if err != nil {
		return Instruction{}, err
	}
	s.mu.Lock()
	s.standbys[clusterID] = StandbyRequest{
		Module:      name,
		Asleep:      asleep,
		Actor:       cleanActor(actor),
		RequestedAt: s.now().UTC().Truncate(time.Second),
		nonce:       ins.Nonce,
	}
	s.mu.Unlock()
	return ins, nil
}

// HandleStandby traite la réponse {type:"standby", nonce, accepted, error} d'un agent, une fois par nonce.
func (s *Service) HandleStandby(clusterID, clusterName string, data []byte) error {
	if !s.Enabled() {
		return ErrUnavailable
	}
	s.mu.Lock()
	msg, err := s.consumeAnswer(clusterID, StandbyType, ActionStandby, data)
	if err != nil {
		s.mu.Unlock()
		return err
	}
	req := s.standbys[clusterID]
	known := req.nonce == msg.Nonce
	if known {
		req.Answered, req.Accepted, req.Error = true, msg.Accepted, msg.Error
		s.standbys[clusterID] = req
	}
	s.mu.Unlock()

	// Une demande plus récente a remplacé celle-ci : le module en cause n'est plus connu, rien n'est publié à tort.
	if s.bus == nil || !known {
		return nil
	}
	ev := events.Event{Source: events.SourceAgent, Kind: events.KindCluster, Subject: clusterName, Severity: events.SeverityInfo}
	switch {
	case !msg.Accepted:
		// Un refus n'a pas de fin : en « cluster », il resterait affiché comme un problème en cours.
		ev.Kind, ev.Severity = events.KindInfo, events.SeverityWarning
		ev.Message = fmt.Sprintf("standby of %q refused by cluster %q: %s", req.Module, clusterName, msg.Error)
	case req.Asleep:
		ev.Message = fmt.Sprintf("module %q put to sleep on cluster %q", req.Module, clusterName)
	default:
		ev.Message = fmt.Sprintf("module %q woken up on cluster %q", req.Module, clusterName)
	}
	s.bus.Publish(ev)
	return nil
}

// Standby renvoie la dernière demande de veille ou de réveil du cluster, s'il y en a une.
func (s *Service) Standby(clusterID string) (StandbyRequest, bool) {
	if s == nil {
		return StandbyRequest{}, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	req, ok := s.standbys[clusterID]
	return req, ok
}
