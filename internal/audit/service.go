package audit

import (
	"bytes"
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
	// instructionWriteTimeout borne l'écriture d'une instruction vers l'agent.
	instructionWriteTimeout = 5 * time.Second
	// maxActorLen borne l'identité reprise dans le message d'activité.
	maxActorLen = 128
)

// Erreurs du service d'audit, traduites en codes HTTP par l'API.
var (
	ErrUnavailable        = errors.New("audit indisponible")
	ErrClusterNotFound    = errors.New("cluster inconnu")
	ErrNotConnected       = errors.New("agent non connecté")
	ErrInvalidMessage     = errors.New("message d'agent invalide")
	ErrUnknownInstruction = errors.New("instruction inconnue")
)

type pendingInstruction struct {
	clusterID     string
	instructionID string
	action        string
	expiresAt     time.Time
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

// Service porte les liaisons d'agents, les instructions en attente et les derniers rapports d'audit.
// Les rapports sont en mémoire : ils repartent à vide au redémarrage, comme les présences.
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
}

// NewService construit le service d'audit. Un signer nil désactive les routes ; now nil utilise l'heure système.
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
	}
}

// Enabled indique si le service peut signer et router des instructions.
func (s *Service) Enabled() bool {
	return s != nil && s.signer != nil && s.registry != nil
}

// PublicKey renvoie la clé publique Ed25519 en base64url, ou vide sans signer.
func (s *Service) PublicKey() string {
	if s == nil || s.signer == nil {
		return ""
	}
	return s.signer.PublicKey()
}

// Attach enregistre la liaison WebSocket active d'un cluster et renvoie la fonction de détachement.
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

// Request signe une instruction d'inventaire, la dépose sur la liaison active du cluster et trace l'envoi dans Activité.
func (s *Service) Request(ctx context.Context, clusterID, actor string) (Instruction, error) {
	if !s.Enabled() {
		return Instruction{}, ErrUnavailable
	}
	views, err := s.registry.List(ctx)
	if err != nil {
		return Instruction{}, err
	}
	clusterName := ""
	for _, v := range views {
		if v.ID == clusterID {
			clusterName = v.Name
			break
		}
	}
	if clusterName == "" {
		return Instruction{}, ErrClusterNotFound
	}
	actor = cleanActor(actor)
	ins, err := s.signer.Sign(ActionInventory, s.now())
	if err != nil {
		return Instruction{}, err
	}
	expiresAt, err := time.Parse(time.RFC3339Nano, ins.ExpiresAt)
	if err != nil {
		return Instruction{}, fmt.Errorf("date d'expiration d'instruction: %w", err)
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
		s.log.Warn("instruction non délivrée", "clusterId", clusterID, "action", ins.Action, "err", err)
		return Instruction{}, ErrNotConnected
	}

	s.log.Info("instruction envoyée", "clusterId", clusterID, "action", ins.Action, "auteur", actor)
	if s.bus != nil {
		s.bus.Publish(events.Event{
			Source:   events.SourceConsole,
			Kind:     events.KindCluster,
			Severity: events.SeverityInfo,
			Subject:  clusterName,
			Message:  fmt.Sprintf("instruction « %s » envoyée au cluster « %s » par %s", ins.Action, clusterName, actor),
		})
	}
	return ins, nil
}

func (s *Service) discardPending(nonce string) {
	s.mu.Lock()
	delete(s.pending, nonce)
	s.mu.Unlock()
}

// HandleInventory traite une réponse {type:"inventory", nonce, inventory} reçue d'un agent.
// Le nonce doit correspondre à une instruction en attente pour ce cluster et non expirée ; il est consommé une seule fois.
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

// Report renvoie le dernier rapport d'audit du cluster, s'il existe.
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
