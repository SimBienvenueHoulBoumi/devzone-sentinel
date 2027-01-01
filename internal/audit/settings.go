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

// ServiceSettings : réglages d'un service. Automatic : il suit la gestion automatique de la mémoire, le reste est ignoré.
type ServiceSettings struct {
	IdleAfter int64
	Economy   bool
	Automatic bool
}

// MemoryPolicy : gestion automatique de la mémoire d'un cluster, et sa limite en pour cent.
type MemoryPolicy struct {
	Automatic bool `json:"automatic"`
	Limit     int  `json:"limit"`
}

// SettingsRequest est le dernier réglage demandé pour un cluster, et la réponse de son agent : celui d'un service
// (Module), ou la gestion automatique de la mémoire (Memory).
type SettingsRequest struct {
	Module      string        `json:"module"`
	IdleAfter   int64         `json:"idleAfter"`
	Economy     bool          `json:"economy"`
	Automatic   bool          `json:"automatic,omitempty"`
	Memory      *MemoryPolicy `json:"memory,omitempty"`
	Actor       string        `json:"actor"`
	RequestedAt time.Time     `json:"requestedAt"`
	Answered    bool          `json:"answered"`
	Accepted    bool          `json:"accepted"`
	Error       string        `json:"error,omitempty"`
	nonce       string
}

func onOff(on bool) string {
	if on {
		return "on"
	}
	return "off"
}

// RequestMemoryPolicy demande à l'agent connecté d'activer ou d'arrêter la gestion automatique de la mémoire, ou d'en
// changer la limite.
func (s *Service) RequestMemoryPolicy(ctx context.Context, clusterID, actor string, p MemoryPolicy) (Instruction, error) {
	if !s.Enabled() {
		return Instruction{}, ErrUnavailable
	}
	view, err := s.clusterView(ctx, clusterID)
	if err != nil {
		return Instruction{}, err
	}
	if view.Base == nil || !view.Base.Allowed {
		return Instruction{}, ErrBootstrapForbidden
	}
	if view.Base.Memory == nil {
		return Instruction{}, ErrSettingsUnsupported
	}
	return s.sendSettings(ctx, view, actor, fmt.Sprintf("memory=%s;limit=%d", onOff(p.Automatic), p.Limit), SettingsRequest{Memory: &p})
}

// sendSettings envoie un réglage et retient la demande jusqu'à la réponse de l'agent.
func (s *Service) sendSettings(ctx context.Context, view clusters.View, actor, params string, req SettingsRequest) (Instruction, error) {
	ins, err := s.send(ctx, view, actor, ActionSettings, params)
	if err != nil {
		return Instruction{}, err
	}
	req.Actor, req.RequestedAt, req.nonce = cleanActor(actor), s.now().UTC().Truncate(time.Second), ins.Nonce
	s.mu.Lock()
	defer s.mu.Unlock()
	s.tunings[view.ID] = req
	return ins, nil
}

// RequestSettings demande à l'agent connecté de changer la veille automatique (IdleAfter, en secondes ; zéro, jamais) et
// le mode économe d'un service, ou de le rendre à la gestion automatique.
func (s *Service) RequestSettings(ctx context.Context, clusterID, actor, name string, wanted ServiceSettings) (Instruction, error) {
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
	case module.IdleAfter == nil || (wanted.Economy && !module.CanEconomize), wanted.Automatic && view.Base.Memory == nil:
		return Instruction{}, ErrSettingsUnsupported
	}
	if wanted.Automatic {
		return s.sendSettings(ctx, view, actor, "module="+name+";idle=auto;economy=auto", SettingsRequest{Module: name, Automatic: true})
	}
	return s.sendSettings(ctx, view, actor, fmt.Sprintf("module=%s;idle=%d;economy=%s", name, wanted.IdleAfter, onOff(wanted.Economy)),
		SettingsRequest{Module: name, IdleAfter: wanted.IdleAfter, Economy: wanted.Economy})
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
		Message: fmt.Sprintf("%s: %s, asked by %s", req.subject(), req.describe(), req.Actor)}
	if !msg.Accepted {
		ev.Severity = events.SeverityWarning
		ev.Message = fmt.Sprintf("settings of %s refused by cluster %q: %s", req.subject(), clusterName, msg.Error)
	}
	s.bus.Publish(ev)
	return nil
}

// subject : ce que la demande règle.
func (r SettingsRequest) subject() string {
	if r.Memory != nil {
		return "memory"
	}
	return fmt.Sprintf("module %q", r.Module)
}

func (r SettingsRequest) describe() string {
	switch {
	case r.Memory != nil && r.Memory.Automatic:
		return fmt.Sprintf("automatic management, limit %d%%", r.Memory.Limit)
	case r.Memory != nil:
		return "automatic management off"
	case r.Automatic:
		return "follows the automatic management"
	}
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
