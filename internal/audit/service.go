package audit

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"

	"github.com/SimBienvenueHoulBoumi/devzone-sentinel/internal/clusters"
	"github.com/SimBienvenueHoulBoumi/devzone-sentinel/internal/events"
)

const (
	// instructionWriteTimeout bounds writing an instruction to the agent.
	instructionWriteTimeout = 5 * time.Second
	// maxActorLen bounds the identity included in the activity message.
	maxActorLen = 128
)

// Audit service errors, translated to HTTP codes by the API.
var (
	ErrUnavailable        = errors.New("audit unavailable")
	ErrClusterNotFound    = errors.New("unknown cluster")
	ErrNotConnected       = errors.New("agent not connected")
	ErrInvalidMessage     = errors.New("invalid agent message")
	ErrUnknownInstruction = errors.New("unknown instruction")
)

type pendingInstruction struct {
	clusterID     string
	instructionID string
	action        string
	expiresAt     time.Time
}

// clusterView returns the registered cluster with its current state, or ErrClusterNotFound.
func (s *Service) clusterView(ctx context.Context, clusterID string) (clusters.View, error) {
	views, err := s.registry.List(ctx)
	if err != nil {
		return clusters.View{}, err
	}
	for _, v := range views {
		if v.ID == clusterID {
			return v, nil
		}
	}
	return clusters.View{}, ErrClusterNotFound
}

type agentConn struct {
	ws *websocket.Conn
	mu sync.Mutex
}

func (c *agentConn) write(ctx context.Context, data []byte) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.ws.Write(ctx, websocket.MessageText, data)
}

// Service holds agent links, pending instructions and the latest audit reports.
// Reports are in memory: they start empty after a restart, like presence states.
type Service struct {
	signer   *Signer
	registry *clusters.Registry
	bus      events.Publisher
	log      *slog.Logger
	now      func() time.Time

	mu      sync.Mutex
	conns   map[string]*agentConn
	pending map[string]pendingInstruction
	reports map[string]Report
	// bootstraps holds the latest bootstrap request of each cluster and the agent's answer.
	bootstraps map[string]BootstrapRequest
	// removals holds the latest module removal of each cluster and the agent's answer.
	removals map[string]RemovalRequest
	// standbys holds the latest standby request of each cluster and the agent's answer.
	standbys map[string]StandbyRequest
	// moves holds the latest version change asked for on each cluster and the agent's answer.
	moves map[string]VersionRequest
	// tunings holds the latest service settings asked for on each cluster and the agent's answer.
	tunings map[string]SettingsRequest
	// repairs holds, by nonce, the channel that receives the agent's answer to a repair.
	repairs map[string]chan agentAnswer
	// supervise receives the reports of remote clusters; nil, they are refused.
	supervise func(clusterID string, report json.RawMessage) error
}

// NewService builds the audit service. A nil signer disables the routes; a nil now uses the system clock.
func NewService(reg *clusters.Registry, signer *Signer, bus events.Publisher, log *slog.Logger, now func() time.Time) *Service {
	if log == nil {
		log = slog.Default()
	}
	if now == nil {
		now = time.Now
	}
	return &Service{
		signer:   signer,
		registry: reg,
		bus:      bus,
		log:      log,
		now:      now,
		conns:    map[string]*agentConn{},
		pending:  map[string]pendingInstruction{},
		reports:  map[string]Report{},

		bootstraps: map[string]BootstrapRequest{},
		removals:   map[string]RemovalRequest{},
		standbys:   map[string]StandbyRequest{},
		moves:      map[string]VersionRequest{},
		tunings:    map[string]SettingsRequest{},
		repairs:    map[string]chan agentAnswer{},
	}
}

// Enabled reports whether the service can sign and route instructions.
func (s *Service) Enabled() bool {
	return s != nil && s.signer != nil && s.registry != nil
}

// PublicKey returns the base64url Ed25519 public key, or empty without a signer.
func (s *Service) PublicKey() string {
	if s == nil || s.signer == nil {
		return ""
	}
	return s.signer.PublicKey()
}

// Attach records the active WebSocket link of a cluster and returns the detach function.
func (s *Service) Attach(clusterID string, ws *websocket.Conn) func() {
	if s == nil || ws == nil {
		return func() {}
	}
	c := &agentConn{ws: ws}
	s.mu.Lock()
	s.conns[clusterID] = c
	s.mu.Unlock()
	return func() {
		s.mu.Lock()
		if s.conns[clusterID] == c {
			delete(s.conns, clusterID)
		}
		s.mu.Unlock()
	}
}

// Request asks the cluster's connected agent for a fresh inventory.
func (s *Service) Request(ctx context.Context, clusterID, actor string) (Instruction, error) {
	if !s.Enabled() {
		return Instruction{}, ErrUnavailable
	}
	view, err := s.clusterView(ctx, clusterID)
	if err != nil {
		return Instruction{}, err
	}
	return s.send(ctx, view, actor, ActionInventory, "")
}

// send delivers an instruction asked by someone and records it in Activity.
func (s *Service) send(ctx context.Context, view clusters.View, actor, action, params string) (Instruction, error) {
	actor = cleanActor(actor)
	ins, err := s.deliver(ctx, view.ID, action, params)
	if err != nil {
		return Instruction{}, err
	}
	s.log.Info("instruction sent", "clusterId", view.ID, "action", ins.Action, "actor", actor)
	if s.bus != nil {
		s.bus.Publish(events.Event{
			Source:   events.SourceConsole,
			Kind:     events.KindCluster,
			Severity: events.SeverityInfo,
			Subject:  view.Name,
			Message:  fmt.Sprintf("instruction %q sent to cluster %q by %s", ins.Action, view.Name, actor),
		})
	}
	return ins, nil
}

// deliver signs an instruction and queues it on the cluster's active link.
func (s *Service) deliver(ctx context.Context, clusterID, action, params string) (Instruction, error) {
	ins, err := s.signer.SignWithParams(action, params, s.now())
	if err != nil {
		return Instruction{}, err
	}
	expiresAt, err := time.Parse(time.RFC3339Nano, ins.ExpiresAt)
	if err != nil {
		return Instruction{}, fmt.Errorf("instruction expiration date: %w", err)
	}

	now := s.now()
	s.mu.Lock()
	for nonce, p := range s.pending {
		if !now.Before(p.expiresAt) {
			delete(s.pending, nonce)
		}
	}
	conn := s.conns[clusterID]
	if conn == nil {
		s.mu.Unlock()
		return Instruction{}, ErrNotConnected
	}
	s.pending[ins.Nonce] = pendingInstruction{
		clusterID:     clusterID,
		instructionID: ins.ID,
		action:        ins.Action,
		expiresAt:     expiresAt,
	}
	s.mu.Unlock()

	payload, err := json.Marshal(ins)
	if err != nil {
		s.discardPending(ins.Nonce)
		return Instruction{}, err
	}
	writeCtx, cancel := context.WithTimeout(ctx, instructionWriteTimeout)
	err = conn.write(writeCtx, payload)
	cancel()
	if err != nil {
		s.discardPending(ins.Nonce)
		s.log.Warn("instruction not delivered", "clusterId", clusterID, "action", ins.Action, "err", err)
		return Instruction{}, ErrNotConnected
	}

	return ins, nil
}

func (s *Service) discardPending(nonce string) {
	s.mu.Lock()
	delete(s.pending, nonce)
	s.mu.Unlock()
}

// Report returns the cluster's latest audit report, if any.
func (s *Service) Report(clusterID string) (Report, bool) {
	if s == nil {
		return Report{}, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	report, ok := s.reports[clusterID]
	return report, ok
}

func cleanActor(actor string) string {
	actor = strings.TrimSpace(actor)
	if actor == "" {
		return "console"
	}
	runes := []rune(actor)
	if len(runes) > maxActorLen {
		actor = string(runes[:maxActorLen])
	}
	return actor
}
