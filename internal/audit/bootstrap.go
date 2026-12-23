package audit

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/SimBienvenueHoulBoumi/devzone-sentinel/internal/events"
)

// Erreurs du bootstrap du socle, traduites en codes HTTP par l'API.
var (
	ErrUnknownModule      = errors.New("module outside the catalog")
	ErrNoModules          = errors.New("no module chosen")
	ErrNoProfile          = errors.New("cluster profile not received yet")
	ErrBootstrapForbidden = errors.New("bootstrap not allowed on this cluster")
	ErrInsufficientMemory = errors.New("not enough allocatable memory")
)

const mi = int64(1) << 20

// ArgoCDMemoryBytes : mémoire demandée par Argo CD, toujours installé avec le socle.
const ArgoCDMemoryBytes = 1024 * mi

// Module est un module du catalogue fermé, aligné sur celui de l'agent (devzone-agent #29) :
// la plateforme ne choisit que des noms, l'agent porte les charts et leurs versions.
type Module struct {
	Name        string `json:"name"`
	MemoryBytes int64  `json:"memoryBytes"`
}

// catalog est l'ordre d'installation proposé à la console.
var catalog = []Module{
	{Name: "traefik", MemoryBytes: 256 * mi},
	{Name: "cert-manager", MemoryBytes: 512 * mi},
	{Name: "cloudnative-pg", MemoryBytes: 256 * mi},
	{Name: "kyverno", MemoryBytes: 1024 * mi},
	{Name: "harbor", MemoryBytes: 2048 * mi},
}

// Catalog renvoie une copie du catalogue des modules du socle.
func Catalog() []Module {
	return append([]Module(nil), catalog...)
}

// BootstrapRequest est la dernière demande de bootstrap d'un cluster et la réponse de son agent.
// Answered reste faux tant que l'agent n'a pas répondu ; Error porte alors le refus de l'agent.
type BootstrapRequest struct {
	Modules     []string  `json:"modules"`
	Actor       string    `json:"actor"`
	RequestedAt time.Time `json:"requestedAt"`
	Answered    bool      `json:"answered"`
	Accepted    bool      `json:"accepted"`
	Error       string    `json:"error,omitempty"`
	nonce       string
}

// resolveModules vérifie les noms choisis (catalogue, sans doublon) et renvoie leur mémoire cumulée, Argo CD compris.
func resolveModules(names []string) ([]string, int64, error) {
	if len(names) == 0 {
		return nil, 0, ErrNoModules
	}
	seen := map[string]bool{}
	out := []string{}
	total := ArgoCDMemoryBytes
	for _, name := range names {
		name = strings.TrimSpace(name)
		if seen[name] {
			continue
		}
		found := false
		for _, m := range catalog {
			if m.Name == name {
				found = true
				total += m.MemoryBytes
				break
			}
		}
		if !found {
			return nil, 0, ErrUnknownModule
		}
		seen[name] = true
		out = append(out, name)
	}
	return out, total, nil
}

// RequestBootstrap demande à l'agent connecté d'installer Argo CD et les modules choisis.
// Refus avant envoi : module hors catalogue, profil inconnu, opt-in absent ou mémoire allouable insuffisante.
func (s *Service) RequestBootstrap(ctx context.Context, clusterID, actor string, names []string) (Instruction, error) {
	if !s.Enabled() {
		return Instruction{}, ErrUnavailable
	}
	modules, needed, err := resolveModules(names)
	if err != nil {
		return Instruction{}, err
	}
	view, err := s.clusterView(ctx, clusterID)
	if err != nil {
		return Instruction{}, err
	}
	if view.Profile == nil {
		return Instruction{}, ErrNoProfile
	}
	if view.Base == nil || !view.Base.Allowed {
		return Instruction{}, ErrBootstrapForbidden
	}
	if needed > view.Profile.Allocatable.MemoryBytes {
		return Instruction{}, ErrInsufficientMemory
	}
	ins, err := s.send(ctx, view, actor, ActionBootstrap, "modules="+strings.Join(modules, ","))
	if err != nil {
		return Instruction{}, err
	}
	s.mu.Lock()
	s.bootstraps[clusterID] = BootstrapRequest{
		Modules:     modules,
		Actor:       cleanActor(actor),
		RequestedAt: s.now().UTC().Truncate(time.Second),
		nonce:       ins.Nonce,
	}
	s.mu.Unlock()
	return ins, nil
}

// HandleBootstrap traite la réponse {type:"bootstrap", nonce, accepted, error} d'un agent.
// Le nonce doit correspondre à une instruction bootstrap en attente pour ce cluster ; il n'est consommé qu'une fois.
func (s *Service) HandleBootstrap(clusterID, clusterName string, data []byte) error {
	if !s.Enabled() {
		return ErrUnavailable
	}
	var msg struct {
		Type     string `json:"type"`
		Nonce    string `json:"nonce"`
		Accepted bool   `json:"accepted"`
		Error    string `json:"error"`
	}
	if err := json.Unmarshal(data, &msg); err != nil || msg.Type != BootstrapType || msg.Nonce == "" {
		return ErrInvalidMessage
	}
	if !validAgentRefusal(msg.Accepted, msg.Error) {
		return ErrInvalidMessage
	}
	now := s.now()
	s.mu.Lock()
	p, ok := s.pending[msg.Nonce]
	if !ok || p.clusterID != clusterID || p.action != ActionBootstrap {
		s.mu.Unlock()
		return ErrUnknownInstruction
	}
	delete(s.pending, msg.Nonce)
	if !now.Before(p.expiresAt) {
		s.mu.Unlock()
		return ErrExpiredInstruction
	}
	req := s.bootstraps[clusterID]
	if req.nonce == msg.Nonce {
		req.Answered, req.Accepted, req.Error = true, msg.Accepted, msg.Error
		s.bootstraps[clusterID] = req
	}
	s.mu.Unlock()

	if s.bus != nil {
		ev := events.Event{Source: events.SourceAgent, Kind: events.KindCluster, Subject: clusterName}
		if msg.Accepted {
			ev.Severity = events.SeverityInfo
			ev.Message = fmt.Sprintf("base bootstrap started on cluster %q: %s", clusterName, strings.Join(req.Modules, ", "))
		} else {
			ev.Severity = events.SeverityWarning
			ev.Message = fmt.Sprintf("base bootstrap refused by cluster %q: %s", clusterName, msg.Error)
		}
		s.bus.Publish(ev)
	}
	return nil
}

// validAgentRefusal n'accepte que les refus connus de l'agent, et aucun motif sur une acceptation.
func validAgentRefusal(accepted bool, reason string) bool {
	if accepted {
		return reason == ""
	}
	switch reason {
	case "not_allowed", "invalid_modules", "busy":
		return true
	}
	return false
}

// Bootstrap renvoie la dernière demande de bootstrap du cluster, s'il y en a une.
func (s *Service) Bootstrap(clusterID string) (BootstrapRequest, bool) {
	if s == nil {
		return BootstrapRequest{}, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	req, ok := s.bootstraps[clusterID]
	return req, ok
}
