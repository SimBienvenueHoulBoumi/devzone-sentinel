package audit

import (
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/SimBienvenueHoulBoumi/devzone-sentinel/internal/clusters"
)

func TestHandleInventoryOncePerNonce(t *testing.T) {
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	svc := &Service{
		signer:   &Signer{},
		registry: clusters.NewRegistry(nil, nil, nil, nil),
		log:      slog.New(slog.NewTextHandler(io.Discard, nil)),
		now:      func() time.Time { return now },
		conns:    map[string]*agentConn{},
		pending: map[string]pendingInstruction{
			"nonce-1": {clusterID: "cluster-1", instructionID: "ins-1", action: ActionInventory, expiresAt: now.Add(InstructionTTL)},
		},
		reports: map[string]Report{},
	}

	inv := validInventory()
	inv.Ingresses = []Ingress{{Namespace: "default", Name: "legacy"}}
	rawInv, err := json.Marshal(inv)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	msg, err := json.Marshal(map[string]any{"type": InventoryType, "nonce": "nonce-1", "inventory": json.RawMessage(rawInv)})
	if err != nil {
		t.Fatalf("marshal message: %v", err)
	}

	if err := svc.HandleInventory("cluster-1", msg); err != nil {
		t.Fatalf("HandleInventory: %v", err)
	}
	report, ok := svc.Report("cluster-1")
	if !ok || !report.GeneratedAt.Equal(now) {
		t.Fatalf("missing report or unexpected date: %+v (%v)", report, ok)
	}
	if c := report.Checks[3]; c.ID != CheckIngressWithoutTLS || c.OK {
		t.Fatalf("Ingress without TLS not detected: %+v", c)
	}

	// Replaying the same response with the same nonce is rejected.
	if err := svc.HandleInventory("cluster-1", msg); !errors.Is(err, ErrUnknownInstruction) {
		t.Fatalf("replay: %v, want ErrUnknownInstruction", err)
	}
}

func TestHandleInventoryRejectsUnknownExpiredAndInvalid(t *testing.T) {
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	newSvc := func(p pendingInstruction) *Service {
		return &Service{
			signer:   &Signer{},
			registry: clusters.NewRegistry(nil, nil, nil, nil),
			log:      slog.New(slog.NewTextHandler(io.Discard, nil)),
			now:      func() time.Time { return now },
			conns:    map[string]*agentConn{},
			pending:  map[string]pendingInstruction{"n": p},
			reports:  map[string]Report{},
		}
	}
	respond := func(nonce string, inventory any) []byte {
		raw, err := json.Marshal(map[string]any{"type": InventoryType, "nonce": nonce, "inventory": inventory})
		if err != nil {
			t.Fatalf("marshal: %v", err)
		}
		return raw
	}
	valid := newSvc(pendingInstruction{clusterID: "c", action: ActionInventory, expiresAt: now.Add(time.Minute)})
	if err := valid.HandleInventory("c", respond("unknown", validInventory())); !errors.Is(err, ErrUnknownInstruction) {
		t.Fatalf("unknown nonce: %v, want ErrUnknownInstruction", err)
	}
	if err := valid.HandleInventory("autre-cluster", respond("n", validInventory())); !errors.Is(err, ErrUnknownInstruction) {
		t.Fatalf("wrong cluster: %v, want ErrUnknownInstruction", err)
	}
	// The wrong cluster does not consume the instruction.
	if err := valid.HandleInventory("c", respond("n", validInventory())); err != nil {
		t.Fatalf("right cluster after refusal: %v", err)
	}

	expired := newSvc(pendingInstruction{clusterID: "c", action: ActionInventory, expiresAt: now.Add(-time.Second)})
	if err := expired.HandleInventory("c", respond("n", validInventory())); !errors.Is(err, ErrExpiredInstruction) {
		t.Fatalf("expired instruction: %v, want ErrExpiredInstruction", err)
	}

	nullInv := newSvc(pendingInstruction{clusterID: "c", action: ActionInventory, expiresAt: now.Add(time.Minute)})
	if err := nullInv.HandleInventory("c", respond("n", nil)); !errors.Is(err, ErrInvalidInventory) {
		t.Fatalf("null inventory: %v, want ErrInvalidInventory", err)
	}
	if _, ok := nullInv.Report("c"); ok {
		t.Fatal("report stored for an invalid inventory")
	}
	// The nonce was consumed even though the response was invalid: a second attempt is unknown.
	if err := nullInv.HandleInventory("c", respond("n", validInventory())); !errors.Is(err, ErrUnknownInstruction) {
		t.Fatalf("replay after invalid response: %v, want ErrUnknownInstruction", err)
	}

	badType := newSvc(pendingInstruction{clusterID: "c", action: ActionInventory, expiresAt: now.Add(time.Minute)})
	if err := badType.HandleInventory("c", []byte(`{"type":"heartbeat","nonce":"n"}`)); !errors.Is(err, ErrInvalidMessage) {
		t.Fatalf("wrong type: %v, want ErrInvalidMessage", err)
	}
}
