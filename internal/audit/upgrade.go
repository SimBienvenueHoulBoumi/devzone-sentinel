package audit

import (
	"context"
	"fmt"

	"github.com/SimBienvenueHoulBoumi/devzone-sentinel/internal/events"
)

// RequestUpgrade demande à l'agent connecté du cluster de passer à version (devzone-agent #222).
// La version est validée par l'appelant (updates) puis par l'agent, qui refuse tout autre format.
func (s *Service) RequestUpgrade(ctx context.Context, clusterID, actor, version string) (Instruction, error) {
	if !s.Enabled() {
		return Instruction{}, ErrUnavailable
	}
	view, err := s.clusterView(ctx, clusterID)
	if err != nil {
		return Instruction{}, err
	}
	return s.send(ctx, view, actor, ActionUpgrade, "version="+version)
}

// HandleUpgrade traite la réponse {type:"upgrade", nonce, accepted, error} d'un agent, une fois par nonce.
func (s *Service) HandleUpgrade(clusterID, clusterName string, data []byte) error {
	if !s.Enabled() {
		return ErrUnavailable
	}
	s.mu.Lock()
	msg, err := s.consumeAnswer(clusterID, UpgradeType, ActionUpgrade, data)
	s.mu.Unlock()
	if err != nil {
		return err
	}
	if s.bus != nil {
		ev := events.Event{Source: events.SourceAgent, Kind: events.KindCluster, Subject: clusterName}
		if msg.Accepted {
			ev.Severity = events.SeverityInfo
			ev.Message = fmt.Sprintf("agent of cluster %q is restarting on its new version", clusterName)
		} else {
			// Un refus n'a pas de fin : en « cluster », il resterait affiché comme un problème en cours.
			ev.Kind, ev.Severity = events.KindInfo, events.SeverityWarning
			ev.Message = fmt.Sprintf("agent upgrade refused by cluster %q: %s", clusterName, msg.Error)
		}
		s.bus.Publish(ev)
	}
	return nil
}
