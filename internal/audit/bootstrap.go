package audit

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/SimBienvenueHoulBoumi/devzone-sentinel/internal/clusters"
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
	// ErrDomainLocked : les services en place ont un autre domaine ; ils changeraient tous d'adresse.
	ErrDomainLocked  = errors.New("the installed services have another domain")
	ErrInvalidDomain = errors.New("domain missing or invalid, or issuer unknown")
)

// IssuerSelfSigned : seul émetteur de certificats que l'agent sait créer (ClusterIssuer autosigné).
const IssuerSelfSigned = "selfsigned"

// domainRe : nom DNS en minuscules, au moins deux étiquettes RFC 1123 ; même règle que l'agent.
var domainRe = regexp.MustCompile(`^([a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?\.)+[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?$`)

const mi = int64(1) << 20

// ArgoCDMemoryBytes : mémoire demandée par Argo CD, toujours installé avec le socle.
const ArgoCDMemoryBytes = 1024 * mi

// inCatalog indique si le nom désigne un module du catalogue.
func inCatalog(catalog []clusters.Module, name string) bool {
	return slices.ContainsFunc(catalog, func(m clusters.Module) bool { return m.Name == name })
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
// l'ordre du catalogue (dépendances d'abord), avec la mémoire à prévoir, Argo CD compris, et le besoin d'un domaine.
// Ceux qui partagent leur mémoire (shares) comptent une fois, pour le plus gros : ils dorment à tour de rôle.
func resolveModules(catalog []clusters.Module, names []string, shares func(clusters.Module) bool) ([]string, int64, bool, error) {
	if len(names) == 0 {
		return nil, 0, false, ErrNoModules
	}
	chosen := map[string]bool{}
	for _, name := range names {
		name = strings.TrimSpace(name)
		if !inCatalog(catalog, name) {
			return nil, 0, false, ErrUnknownModule
		}
		chosen[name] = true
	}
	out := []string{}
	total, largest := ArgoCDMemoryBytes, int64(0)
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
		if shares(m) {
			largest = max(largest, m.MemoryBytes)
		} else {
			total += m.MemoryBytes
		}
		out = append(out, m.Name)
	}
	return out, total + largest, needsDomain, nil
}

// bootstrapParams construit les paramètres signés : modules, puis domaine et émetteur s'ils sont choisis.
// Refus : domaine manquant (module qui en a besoin) ou invalide, émetteur inconnu, sans cert-manager, ou absent
// pour un module qui l'exige (sso).
func bootstrapParams(catalog []clusters.Module, modules []string, needsDomain bool, domain, issuer string) (string, error) {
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
	view, err := s.clusterView(ctx, clusterID)
	if err != nil {
		return Instruction{}, err
	}
	catalog := view.Base.CatalogOrLegacy()
	modules, needed, needsDomain, err := resolveModules(catalog, input.Modules, view.Base.SharesMemory)
	if err != nil {
		return Instruction{}, err
	}
	params, err := bootstrapParams(catalog, modules, needsDomain, input.Domain, input.Issuer)
	if err != nil {
		return Instruction{}, err
	}
	if view.Profile == nil {
		return Instruction{}, ErrNoProfile
	}
	if view.Base == nil || !view.Base.Allowed {
		return Instruction{}, ErrBootstrapForbidden
	}
	if input.Domain != "" && view.Base.Domain != "" && input.Domain != view.Base.Domain {
		return Instruction{}, ErrDomainLocked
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
	case "not_allowed", "invalid_modules", "busy", "invalid_version", "failed", "unsupported", "invalid_target", "protected", "not_installed", "asleep", "no_version", "domain_locked":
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
