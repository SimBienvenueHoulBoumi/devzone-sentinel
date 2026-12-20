package audit

import (
	"bytes"
	"encoding/json"
)

// HandleInventory processes an inventory response {type:"inventory", nonce, inventory} from an agent.
// The nonce must match a pending non-expired instruction for this cluster; it is consumed only once.
func (s *Service) HandleInventory(clusterID string, data []byte) error {
	if !s.Enabled() {
		return ErrUnavailable
	}
	var msg struct {
		Type      string          `json:"type"`
		Nonce     string          `json:"nonce"`
		Inventory json.RawMessage `json:"inventory"`
	}
	if err := json.Unmarshal(data, &msg); err != nil || msg.Type != InventoryType || msg.Nonce == "" {
		return ErrInvalidMessage
	}
	now := s.now()
	s.mu.Lock()
	p, ok := s.pending[msg.Nonce]
	if !ok || p.clusterID != clusterID || p.action != ActionInventory {
		s.mu.Unlock()
		return ErrUnknownInstruction
	}
	delete(s.pending, msg.Nonce)
	s.mu.Unlock()
	if !now.Before(p.expiresAt) {
		return ErrExpiredInstruction
	}

	raw := bytes.TrimSpace(msg.Inventory)
	if len(raw) == 0 || raw[0] != '{' {
		return ErrInvalidInventory
	}
	var inv Inventory
	if err := json.Unmarshal(raw, &inv); err != nil {
		return ErrInvalidInventory
	}
	if err := ValidateInventory(inv); err != nil {
		return ErrInvalidInventory
	}
	report := Evaluate(clusterID, inv, now)
	s.mu.Lock()
	s.reports[clusterID] = report
	s.mu.Unlock()
	return nil
}
