package audit

import (
	"bytes"
	"context"
	"encoding/json"
)

const (
	// ActionSupervision asks the agent for the state of its cluster (devzone-agent #350).
	ActionSupervision = "supervision"
	// SupervisionType is the type of the agent's answer.
	SupervisionType = "supervision"
)

// WithSupervision sets what receives the reports of remote clusters.
func (s *Service) WithSupervision(handle func(clusterID string, report json.RawMessage) error) *Service {
	s.supervise = handle
	return s
}

// RequestSupervision asks a cluster for its state. It is a routine read, sent every minute: Activity does not record it.
func (s *Service) RequestSupervision(ctx context.Context, clusterID string) error {
	if !s.Enabled() {
		return ErrUnavailable
	}
	_, err := s.deliver(ctx, clusterID, ActionSupervision, "")
	return err
}

// HandleSupervision passes on the report {type:"supervision", nonce, report} of an agent, once, for a pending request.
// A late answer is dropped without closing the link: the next report comes within a minute.
func (s *Service) HandleSupervision(clusterID string, data []byte) error {
	if !s.Enabled() || s.supervise == nil {
		return ErrUnavailable
	}
	var msg struct {
		Type   string          `json:"type"`
		Nonce  string          `json:"nonce"`
		Report json.RawMessage `json:"report"`
	}
	if err := json.Unmarshal(data, &msg); err != nil || msg.Type != SupervisionType || msg.Nonce == "" {
		return ErrInvalidMessage
	}
	now := s.now()
	s.mu.Lock()
	p, ok := s.pending[msg.Nonce]
	if ok && p.clusterID == clusterID && p.action == ActionSupervision {
		delete(s.pending, msg.Nonce)
	} else {
		ok = false
	}
	s.mu.Unlock()
	if !ok || !now.Before(p.expiresAt) {
		s.log.Debug("late supervision report dropped", "clusterId", clusterID)
		return nil
	}
	if raw := bytes.TrimSpace(msg.Report); len(raw) == 0 || raw[0] != '{' {
		return ErrInvalidMessage
	}
	return s.supervise(clusterID, msg.Report)
}
