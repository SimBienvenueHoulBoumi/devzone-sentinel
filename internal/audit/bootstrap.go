package audit

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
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
	ErrMissingDependency  = errors.New("a chosen module requires another module")
	ErrInvalidDomain      = errors.New("domain missing or invalid, or issuer unknown")
)

// IssuerSelfSigned : seul émetteur de certificats que l'agent sait créer (ClusterIssuer autosigné).
const IssuerSelfSigned = "selfsigned"

// domainRe : nom DNS en minuscules, au moins deux étiquettes RFC 1123 ; même règle que l'agent.
var domainRe = regexp.MustCompile(`^([a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?\.)+[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?$`)

const mi = int64(1) << 20

// ArgoCDMemoryBytes : mémoire demandée par Argo CD, toujours installé avec le socle.
const ArgoCDMemoryBytes = 1024 * mi

// Module est un module du catalogue fermé, aligné sur celui de l'agent (devzone-agent #29) :
// la plateforme ne choisit que des noms, l'agent porte les charts et leurs versions.
type Module struct {
	Name        string `json:"name"`
	MemoryBytes int64  `json:"memoryBytes"`
	// Requires : modules à choisir avec celui-ci (l'agent refuse sinon).
	Requires []string `json:"requires"`
	// NeedsDomain : le module publie une adresse sous le domaine de la demande.
	NeedsDomain bool `json:"needsDomain"`
	// NeedsIssuer : le module exige l'émetteur autosigné (il vérifie Zitadel avec la CA de son certificat).
	NeedsIssuer bool `json:"needsIssuer"`
}

// catalog est l'ordre d'installation proposé à la console.
var catalog = []Module{
	{Name: "traefik", MemoryBytes: 256 * mi},
	{Name: "cert-manager", MemoryBytes: 512 * mi},
	{Name: "cloudnative-pg", MemoryBytes: 256 * mi},
	{Name: "kyverno", MemoryBytes: 1024 * mi},
	{Name: "harbor", MemoryBytes: 2048 * mi},
	{Name: "zitadel", MemoryBytes: 1536 * mi, Requires: []string{"traefik", "cloudnative-pg"}, NeedsDomain: true},
	{Name: "sso", MemoryBytes: 128 * mi, Requires: []string{"traefik", "cert-manager", "zitadel"}, NeedsDomain: true, NeedsIssuer: true},
	{Name: "nexus", MemoryBytes: 3072 * mi, Requires: []string{"traefik"}, NeedsDomain: true},
	{Name: "monitoring", MemoryBytes: 2048 * mi, Requires: []string{"traefik"}, NeedsDomain: true},
	{Name: "gitlab", MemoryBytes: 5 * 1024 * mi, Requires: []string{"traefik", "cloudnative-pg"}, NeedsDomain: true},
	{Name: "devzone-org-operator", MemoryBytes: 256 * mi, Requires: []string{"zitadel"}, NeedsDomain: true},
}

// Catalog renvoie une copie du catalogue des modules du socle ; requires vaut [] plutôt que null.
func Catalog() []Module {
	out := make([]Module, len(catalog))
	for i, m := range catalog {
		m.Requires = append([]string{}, m.Requires...)
		out[i] = m
	}
	return out
}

// inCatalog indique si le nom désigne un module du catalogue.
func inCatalog(name string) bool {
	for _, m := range catalog {
		if m.Name == name {
			return true
		}
	}
	return false
}

// BootstrapRequest est la dernière demande de bootstrap d'un cluster et la réponse de son agent.
// Answered reste faux tant que l'agent n'a pas répondu ; Error porte alors le refus de l'agent.
type BootstrapRequest struct {
	Modules     []string  `json:"modules"`
	Domain      string    `json:"domain,omitempty"`
	Issuer      string    `json:"issuer,omitempty"`
	Actor       string    `json:"actor"`
	RequestedAt time.Time `json:"requestedAt"`
	Answered    bool      `json:"answered"`
	Accepted    bool      `json:"accepted"`
	Error       string    `json:"error,omitempty"`
	nonce       string
}

// resolveModules vérifie les noms choisis (catalogue, sans doublon, dépendances présentes) et les renvoie dans
// l'ordre du catalogue (dépendances d'abord), avec leur mémoire cumulée, Argo CD compris, et le besoin d'un domaine.
func resolveModules(names []string) ([]string, int64, bool, error) {
	if len(names) == 0 {
		return nil, 0, false, ErrNoModules
	}
	chosen := map[string]bool{}
	for _, name := range names {
		name = strings.TrimSpace(name)
		if !inCatalog(name) {
			return nil, 0, false, ErrUnknownModule
		}
		chosen[name] = true
	}
	out := []string{}
	total := ArgoCDMemoryBytes
	needsDomain := false
	for _, m := range catalog {
		if !chosen[m.Name] {
			continue
		}
		for _, dep := range m.Requires {
			if !chosen[dep] {
				return nil, 0, false, ErrMissingDependency
			}
		}
		needsDomain = needsDomain || m.NeedsDomain
		total += m.MemoryBytes
		out = append(out, m.Name)
	}
	return out, total, needsDomain, nil
}

// bootstrapParams construit les paramètres signés : modules, puis domaine et émetteur s'ils sont choisis.
// Refus : domaine manquant (module qui en a besoin) ou invalide, émetteur inconnu, sans cert-manager, ou absent
// pour un module qui l'exige (sso).
func bootstrapParams(modules []string, needsDomain bool, domain, issuer string) (string, error) {
	params := "modules=" + strings.Join(modules, ",")
	if domain != "" {
		if len(domain) > 253 || !domainRe.MatchString(domain) {
			return "", ErrInvalidDomain
		}
		params += ";domain=" + domain
	} else if needsDomain {
		return "", ErrInvalidDomain
	}
	if issuer == "" {
		for _, name := range modules {
			for _, m := range catalog {
				if m.Name == name && m.NeedsIssuer {
					return "", ErrInvalidDomain
				}
			}
		}
	}
	if issuer != "" {
		if issuer != IssuerSelfSigned {
			return "", ErrInvalidDomain
		}
		hasCertManager := false
		for _, m := range modules {
			hasCertManager = hasCertManager || m == "cert-manager"
		}
		if !hasCertManager {
			return "", ErrMissingDependency
		}
		params += ";issuer=" + issuer
	}
	if len(params) > MaxParams {
		return "", ErrInvalidDomain
	}
	return params, nil
}

// BootstrapInput : choix de la console pour un bootstrap (modules, domaine et émetteur facultatifs).
type BootstrapInput struct {
	Modules []string
	Domain  string
	Issuer  string
}

// RequestBootstrap demande à l'agent connecté d'installer Argo CD et les modules choisis.
// Refus avant envoi : module hors catalogue ou dépendance absente, domaine ou émetteur invalide, profil inconnu,
// opt-in absent ou mémoire allouable insuffisante.
func (s *Service) RequestBootstrap(ctx context.Context, clusterID, actor string, input BootstrapInput) (Instruction, error) {
	if !s.Enabled() {
		return Instruction{}, ErrUnavailable
	}
	modules, needed, needsDomain, err := resolveModules(input.Modules)
	if err != nil {
		return Instruction{}, err
	}
	params, err := bootstrapParams(modules, needsDomain, input.Domain, input.Issuer)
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
	ins, err := s.send(ctx, view, actor, ActionBootstrap, params)
	if err != nil {
		return Instruction{}, err
	}
	s.mu.Lock()
	s.bootstraps[clusterID] = BootstrapRequest{
		Modules:     modules,
		Domain:      input.Domain,
		Issuer:      input.Issuer,
		Actor:       cleanActor(actor),
		RequestedAt: s.now().UTC().Truncate(time.Second),
		nonce:       ins.Nonce,
	}
	s.mu.Unlock()
	return ins, nil
}

// agentAnswer est la réponse immédiate d'un agent à une instruction bootstrap ou remove-module.
type agentAnswer struct {
	Type     string `json:"type"`
	Nonce    string `json:"nonce"`
	Accepted bool   `json:"accepted"`
	Error    string `json:"error"`
}

// consumeAnswer lit la réponse, vérifie qu'elle répond à une instruction action en attente pour ce cluster
// et consomme son nonce. Appelée avec s.mu verrouillé ; le verrou reste pris au retour sans erreur.
func (s *Service) consumeAnswer(clusterID, msgType, action string, data []byte) (agentAnswer, error) {
	var msg agentAnswer
	if err := json.Unmarshal(data, &msg); err != nil || msg.Type != msgType || msg.Nonce == "" {
		return msg, ErrInvalidMessage
	}
	if !validAgentRefusal(msg.Accepted, msg.Error) {
		return msg, ErrInvalidMessage
	}
	p, ok := s.pending[msg.Nonce]
	if !ok || p.clusterID != clusterID || p.action != action {
		return msg, ErrUnknownInstruction
	}
	delete(s.pending, msg.Nonce)
	if !s.now().Before(p.expiresAt) {
		return msg, ErrExpiredInstruction
	}
	return msg, nil
}

// HandleBootstrap traite la réponse {type:"bootstrap", nonce, accepted, error} d'un agent.
// Le nonce doit correspondre à une instruction bootstrap en attente pour ce cluster ; il n'est consommé qu'une fois.
func (s *Service) HandleBootstrap(clusterID, clusterName string, data []byte) error {
	if !s.Enabled() {
		return ErrUnavailable
	}
	s.mu.Lock()
	msg, err := s.consumeAnswer(clusterID, BootstrapType, ActionBootstrap, data)
	if err != nil {
		s.mu.Unlock()
		return err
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
			// Un refus n'a pas de fin : en « cluster », il resterait affiché comme un problème en cours.
			ev.Kind, ev.Severity = events.KindInfo, events.SeverityWarning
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
	case "not_allowed", "invalid_modules", "busy", "invalid_version", "failed", "unsupported", "invalid_target", "protected", "not_installed", "asleep", "no_version":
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

// ErrModuleNotInstalled : le module à retirer n'est pas dans le socle du cluster.
var ErrModuleNotInstalled = errors.New("module not installed on this cluster")

// ErrNotErasable : les données de ce module ne peuvent pas être effacées, ou l'agent est trop ancien pour le faire.
var ErrNotErasable = errors.New("module data cannot be erased on this cluster")

// ErrModuleRemoving : le module est déjà en cours de retrait.
var ErrModuleRemoving = errors.New("module already being removed")

// RemovalRequest est le dernier retrait de module demandé pour un cluster et la réponse de son agent.
type RemovalRequest struct {
	Module string `json:"module"`
	// EraseData : les données du module sont effacées avec lui.
	EraseData   bool      `json:"eraseData"`
	Actor       string    `json:"actor"`
	RequestedAt time.Time `json:"requestedAt"`
	Answered    bool      `json:"answered"`
	Accepted    bool      `json:"accepted"`
	Error       string    `json:"error,omitempty"`
	nonce       string
}

// RequestRemoval demande à l'agent connecté de retirer un module du socle (son Application Argo CD), et ses données
// si erase.
// Refus avant envoi : module hors catalogue, opt-in absent, module absent du socle.
func (s *Service) RequestRemoval(ctx context.Context, clusterID, actor, name string, erase bool) (Instruction, error) {
	if !s.Enabled() {
		return Instruction{}, ErrUnavailable
	}
	if !inCatalog(name) {
		return Instruction{}, ErrUnknownModule
	}
	view, err := s.clusterView(ctx, clusterID)
	if err != nil {
		return Instruction{}, err
	}
	if view.Base == nil || !view.Base.Allowed {
		return Instruction{}, ErrBootstrapForbidden
	}
	installed, erasable, removing := false, false, false
	for _, m := range view.Base.Modules {
		if m.Name == name {
			installed, erasable, removing = true, m.Erasable, m.Removing
		}
	}
	params := "module=" + name
	if erase {
		params += ";data=erase"
	}
	switch {
	case !installed:
		return Instruction{}, ErrModuleNotInstalled
	case removing:
		return Instruction{}, ErrModuleRemoving
	case erase && !erasable:
		return Instruction{}, ErrNotErasable
	}
	ins, err := s.send(ctx, view, actor, ActionRemoveModule, params)
	if err != nil {
		return Instruction{}, err
	}
	s.mu.Lock()
	s.removals[clusterID] = RemovalRequest{
		Module:      name,
		EraseData:   erase,
		Actor:       cleanActor(actor),
		RequestedAt: s.now().UTC().Truncate(time.Second),
		nonce:       ins.Nonce,
	}
	s.mu.Unlock()
	return ins, nil
}

// HandleRemoval traite la réponse {type:"remove-module", nonce, accepted, error} d'un agent, une fois par nonce.
func (s *Service) HandleRemoval(clusterID, clusterName string, data []byte) error {
	if !s.Enabled() {
		return ErrUnavailable
	}
	s.mu.Lock()
	msg, err := s.consumeAnswer(clusterID, RemoveModuleType, ActionRemoveModule, data)
	if err != nil {
		s.mu.Unlock()
		return err
	}
	req := s.removals[clusterID]
	if req.nonce == msg.Nonce {
		req.Answered, req.Accepted, req.Error = true, msg.Accepted, msg.Error
		s.removals[clusterID] = req
	}
	s.mu.Unlock()

	if s.bus != nil {
		ev := events.Event{Source: events.SourceAgent, Kind: events.KindCluster, Subject: clusterName}
		if msg.Accepted {
			ev.Severity = events.SeverityInfo
			kept := "data kept"
			if req.EraseData {
				kept = "data being erased"
			}
			ev.Message = fmt.Sprintf("base module %q removed from cluster %q by %s, %s", req.Module, clusterName, req.Actor, kept)
		} else {
			// Un refus n'a pas de fin : en « cluster », il resterait affiché comme un problème en cours.
			ev.Kind, ev.Severity = events.KindInfo, events.SeverityWarning
			ev.Message = fmt.Sprintf("base module removal refused by cluster %q: %s", clusterName, msg.Error)
		}
		s.bus.Publish(ev)
	}
	return nil
}

// Removal renvoie le dernier retrait de module demandé pour le cluster, s'il y en a un.
func (s *Service) Removal(clusterID string) (RemovalRequest, bool) {
	if s == nil {
		return RemovalRequest{}, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	req, ok := s.removals[clusterID]
	return req, ok
}
