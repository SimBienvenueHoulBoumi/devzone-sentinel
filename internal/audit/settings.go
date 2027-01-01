package audit

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/SimBienvenueHoulBoumi/devzone-sentinel/internal/clusters"
	"github.com/SimBienvenueHoulBoumi/devzone-sentinel/internal/events"
)

const (
	// ActionSettings asks the agent to change the automatic sleep and the economical mode of one service (devzone-agent #297).
	ActionSettings = "settings"
	// SettingsType is the type of the agent's answer to a settings instruction.
	SettingsType = "settings"
)

// ErrSettingsUnsupported : ce module n'a pas ce réglage, ou l'agent est trop ancien.
var ErrSettingsUnsupported = errors.New("setting not available on this cluster")

// SettingsRequest est le dernier réglage de service demandé pour un cluster, et la réponse de son agent.
type SettingsRequest struct {
	Module      string    `json:"module"`
	IdleAfter   int64     `json:"idleAfter"`
	Economy     bool      `json:"economy"`
	Actor       string    `json:"actor"`
	RequestedAt time.Time `json:"requestedAt"`
	Answered    bool      `json:"answered"`
	Accepted    bool      `json:"accepted"`
	Error       string    `json:"error,omitempty"`
	nonce       string
}

// RequestSettings demande à l'agent connecté de changer la veille automatique (idleAfter, en secondes ; zéro, jamais) et
// le mode économe d'un service.
func (s *Service) RequestSettings(ctx context.Context, clusterID, actor, name string, idleAfter int64, economy bool) (Instruction, error) {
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
	var module *clusters.ModuleStatus
	for i := range view.Base.Modules {
		if view.Base.Modules[i].Name == name {
			module = &view.Base.Modules[i]
		}
	}
	switch {
	case module == nil:
		return Instruction{}, ErrModuleNotInstalled
	case module.IdleAfter == nil || (economy && !module.CanEconomize):
		return Instruction{}, ErrSettingsUnsupported
	}
	state := "off"
	if economy {
		state = "on"
	}
	ins, err := s.send(ctx, view, actor, ActionSettings, fmt.Sprintf("module=%s;idle=%d;economy=%s", name, idleAfter, state))
	if err != nil {
		return Instruction{}, err
	}
	s.mu.Lock()
	s.tunings[clusterID] = SettingsRequest{
		Module:      name,
		IdleAfter:   idleAfter,
		Economy:     economy,
		Actor:       cleanActor(actor),
		RequestedAt: s.now().UTC().Truncate(time.Second),
		nonce:       ins.Nonce,
	}
	s.mu.Unlock()
	return ins, nil
}

// HandleSettings traite la réponse {type:"settings", nonce, accepted, error} d'un agent, une fois par nonce.
func (s *Service) HandleSettings(clusterID, clusterName string, data []byte) error {
	if !s.Enabled() {
		return ErrUnavailable
	}
	s.mu.Lock()
	msg, err := s.consumeAnswer(clusterID, SettingsType, ActionSettings, data)
	if err != nil {
		s.mu.Unlock()
		return err
	}
	req := s.tunings[clusterID]
	known := req.nonce == msg.Nonce
	if known {
		req.Answered, req.Accepted, req.Error = true, msg.Accepted, msg.Error
		s.tunings[clusterID] = req
	}
	s.mu.Unlock()
	if s.bus == nil || !known {
		return nil
	}
	ev := events.Event{Source: events.SourceAgent, Kind: events.KindInfo, Subject: clusterName, Severity: events.SeverityInfo,
		Message: fmt.Sprintf("module %q: %s, asked by %s", req.Module, req.describe(), req.Actor)}
	if !msg.Accepted {
		ev.Severity = events.SeverityWarning
		ev.Message = fmt.Sprintf("settings of %q refused by cluster %q: %s", req.Module, clusterName, msg.Error)
	}
	s.bus.Publish(ev)
	return nil
}

func (r SettingsRequest) describe() string {
	sleep := "no automatic sleep"
	if r.IdleAfter > 0 {
		sleep = "automatic sleep after " + (time.Duration(r.IdleAfter) * time.Second).String() + " without activity"
	}
	if r.Economy {
		return sleep + ", economical mode"
	}
	return sleep
}

// Settings renvoie le dernier réglage de service demandé pour le cluster, s'il y en a un.
func (s *Service) Settings(clusterID string) (SettingsRequest, bool) {
	if s == nil {
		return SettingsRequest{}, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	req, ok := s.tunings[clusterID]
	return req, ok
}
