package audit

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/SimBienvenueHoulBoumi/devzone-sentinel/internal/clusters"
	"github.com/SimBienvenueHoulBoumi/devzone-sentinel/internal/events"
)

const (
	// ActionUpdate asks the agent to move one service to another version (devzone-agent #285).
	ActionUpdate = "update"
	// UpdateType is the type of the agent's answer to an update instruction.
	UpdateType = "update"
	// ToNew and ToPrevious : la plus récente, ou celle d'avant ; sinon une version que l'agent propose.
	ToNew, ToPrevious = "new", "previous"
)

var (
	// ErrNoVersion : aucune version plus récente, ou aucune à laquelle revenir.
	ErrNoVersion = errors.New("no version to move this module to")
	// ErrModuleAsleep : un service en veille est d'abord réveillé.
	ErrModuleAsleep = errors.New("module asleep")
	// ErrModuleMoving : une mise à jour avance déjà sur ce cluster.
	ErrModuleMoving = errors.New("a module is already being updated")
)

// VersionRequest est le dernier changement de version demandé pour un cluster, et la réponse de son agent.
type VersionRequest struct {
	Module      string    `json:"module"`
	To          string    `json:"to"`
	Version     string    `json:"version"`
	Actor       string    `json:"actor"`
	RequestedAt time.Time `json:"requestedAt"`
	Answered    bool      `json:"answered"`
	Accepted    bool      `json:"accepted"`
	Error       string    `json:"error,omitempty"`
	nonce       string
}

// RequestVersion demande à l'agent connecté d'amener un service à la version to : ToNew, ToPrevious, ou l'une de celles
// qu'il propose. L'agent vérifie à son tour.
func (s *Service) RequestVersion(ctx context.Context, clusterID, actor, name, to string) (Instruction, error) {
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
	for i, m := range view.Base.Modules {
		if m.Update.Moving() {
			return Instruction{}, ErrModuleMoving
		}
		if m.Name == name {
			module = &view.Base.Modules[i]
		}
	}
	if module == nil {
		return Instruction{}, ErrModuleNotInstalled
	}
	back := to == ToPrevious
	version := ""
	switch {
	case back:
		version = module.Previous
	case to == ToNew:
		version = module.Available
	case slices.Contains(module.Choices, to):
		version = to
	}
	switch {
	case version == "":
		return Instruction{}, ErrNoVersion
	case module.Removing:
		return Instruction{}, ErrModuleRemoving
	// Un retour interrompu laisse le service arrêté : le redemander est la seule issue.
	case module.Asleep && (!back || module.Update == nil):
		return Instruction{}, ErrModuleAsleep
	}
	ins, err := s.send(ctx, view, actor, ActionUpdate, "module="+name+";to="+to)
	if err != nil {
		return Instruction{}, err
	}
	s.mu.Lock()
	s.moves[clusterID] = VersionRequest{
		Module:      name,
		To:          to,
		Version:     version,
		Actor:       cleanActor(actor),
		RequestedAt: s.now().UTC().Truncate(time.Second),
		nonce:       ins.Nonce,
	}
	s.mu.Unlock()
	return ins, nil
}

// HandleUpdate traite la réponse {type:"update", nonce, accepted, error} d'un agent, une fois par nonce.
func (s *Service) HandleUpdate(clusterID, clusterName string, data []byte) error {
	if !s.Enabled() {
		return ErrUnavailable
	}
	s.mu.Lock()
	msg, err := s.consumeAnswer(clusterID, UpdateType, ActionUpdate, data)
	if err != nil {
		s.mu.Unlock()
		return err
	}
	req := s.moves[clusterID]
	known := req.nonce == msg.Nonce
	if known {
		req.Answered, req.Accepted, req.Error = true, msg.Accepted, msg.Error
		s.moves[clusterID] = req
	}
	s.mu.Unlock()
	if s.bus == nil || !known {
		return nil
	}
	ev := events.Event{Source: events.SourceAgent, Kind: events.KindInfo, Subject: clusterName, Severity: events.SeverityInfo,
		Message: fmt.Sprintf("module %q: move to version %s asked by %s", req.Module, req.Version, req.Actor)}
	if !msg.Accepted {
		ev.Severity = events.SeverityWarning
		ev.Message = fmt.Sprintf("update of %q refused by cluster %q: %s", req.Module, clusterName, msg.Error)
	}
	s.bus.Publish(ev)
	return nil
}

// Version renvoie le dernier changement de version demandé pour le cluster, s'il y en a un.
func (s *Service) Version(clusterID string) (VersionRequest, bool) {
	if s == nil {
		return VersionRequest{}, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	req, ok := s.moves[clusterID]
	return req, ok
}
