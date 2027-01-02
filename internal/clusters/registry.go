package clusters

import (
	"context"
	"crypto/subtle"
	"fmt"
	"log/slog"
	"regexp"
	"sync"
	"time"

	"github.com/SimBienvenueHoulBoumi/devzone-sentinel/internal/events"
)

const (
	// StatusPending : le cluster est enregistré, mais aucun message de vie n'a encore été reçu.
	StatusPending = "pending"
	// StatusConnected : un message de vie a moins de OfflineAfter.
	StatusConnected = "connected"
	// StatusUnreachable : le dernier message de vie a OfflineAfter ou plus.
	StatusUnreachable = "unreachable"

	// RegistrationTTL est la durée de validité d'un jeton d'enregistrement.
	RegistrationTTL = time.Hour
	// OfflineAfter est le délai sans message de vie au-delà duquel un cluster est injoignable.
	OfflineAfter = 45 * time.Second
	// sweepInterval est la période de contrôle des injoignables ; un changement d'état est publié au plus tard avec ce retard.
	sweepInterval = 5 * time.Second

	// maxNodes et maxFieldLen bornent les données envoyées par un agent : une demande abusive ne doit pas gonfler la mémoire.
	maxNodes    = 500
	maxFieldLen = 253
)

// validName valide le nom d'un cluster : minuscules, chiffres, tirets ou soulignés, 63 caractères au plus.
// Pourquoi restreindre : le nom sert d'étiquette dans la console et dans les événements.
var validName = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,62}$`)

// validEnvironments liste les environnements admis. Une valeur inconnue casserait le regroupement de la console.
var validEnvironments = map[string]bool{"dev": true, "recette": true, "prod": true}

// NodeStatus est l'état d'un nœud tel que l'agent le rapporte.
type NodeStatus struct {
	Name  string `json:"name"`
	Ready bool   `json:"ready"`
}

// AgentInfo regroupe ce que l'agent rapporte de son cluster, à l'échange comme dans chaque message de vie.
type AgentInfo struct {
	KubeVersion  string
	AgentVersion string
	Nodes        []NodeStatus
	// Profile : profil du cluster (#102), nil tant que l'agent ne l'a pas envoyé.
	Profile *Profile
	// Base : état du socle (#102), nil pour un agent sans bootstrap.
	Base *Base
	// Health : pression des nœuds, OOMKilled et évictions récents (#213), nil pour un agent qui ne les rapporte pas.
	Health *Health
	// RepairKinds : réparations que l'agent sait faire et que le propriétaire accepte (#233) ; Repairs : leurs issues.
	RepairKinds []string
	Repairs     []RepairResult
	// Supervision : l'agent sait rapporter l'état de son cluster (#291).
	Supervision bool
}

// Created est le résultat de la création d'un enregistrement. Token n'est renvoyé qu'ici, une seule fois.
type Created struct {
	RegistrationID string
	Token          string
	ExpiresAt      time.Time
}

// View est un cluster tel qu'il est présenté à la console. Il ne contient jamais de jeton ni d'empreinte.
type View struct {
	ID          string       `json:"id"`
	Name        string       `json:"name"`
	Environment string       `json:"environment"`
	Status      string       `json:"status"`
	LastSeen    *time.Time   `json:"lastSeen"`
	KubeVersion string       `json:"kubeVersion"`
	Nodes       []NodeStatus `json:"nodes"`
	// Profile : profil détecté à la connexion de l'agent (#102), null tant qu'il n'est pas connu.
	Profile *Profile `json:"profile"`
	// Base : état du socle rapporté par l'agent (#102), null tant qu'il n'est pas connu.
	Base *Base `json:"base"`
	// AgentVersion : version rapportée par l'agent (#220), vide tant qu'il ne s'est pas connecté.
	AgentVersion string `json:"agentVersion,omitempty"`
	// Current : ce cluster héberge la console ; ses liens, ses applications et ses mesures sont les seuls qu'elle lit.
	Current bool `json:"current,omitempty"`
	// Installed : voir Cluster.
	Installed bool `json:"-"`
	// Supervision : voir AgentInfo.
	Supervision bool `json:"-"`
}

// presence est l'état d'un agent gardé en mémoire : il ne survit pas au redémarrage, les agents se reconnectent.
type presence struct {
	name     string
	lastSeen time.Time
	info     AgentInfo
	// reported est le dernier état publié dans le journal d'événements ; vide avant tout événement.
	reported string
	// health : faits de santé déjà publiés (pression en cours, OOMKilled et évictions vus).
	health healthState
	// attention : services dont l'alerte est ouverte.
	attention map[string]bool
	// updates : dernière mise à jour vue pour chaque service.
	updates map[string]ModuleUpdate
	// asleep : services vus en veille au dernier message de vie.
	asleep map[string]bool
}

// Registry tient le registre des clusters : enregistrements en attente, échange des jetons, présence des agents.
// Les écritures passent par un verrou unique, ce qui rend l'usage unique d'un jeton indivisible dans ce processus ;
// le resourceVersion de la ConfigMap le garantit aussi entre plusieurs réplicas.
type Registry struct {
	store *Store
	bus   events.Publisher
	log   *slog.Logger
	now   func() time.Time

	mu       sync.Mutex
	presence map[string]*presence
	// started : démarrage du registre ; borne les faits de santé publiés au premier battement d'un agent.
	started time.Time
	// local : nom du cluster qui héberge la console ; vide s'il n'est pas connu.
	local string
}

// WithLocal donne le nom du cluster qui héberge la console. À appeler avant de servir les requêtes.
func (r *Registry) WithLocal(name string) *Registry {
	r.local = name
	return r
}

// NewRegistry crée le registre. bus peut être nil ; now est injectable pour que les tests avancent le temps.
func NewRegistry(store *Store, bus events.Publisher, log *slog.Logger, now func() time.Time) *Registry {
	if log == nil {
		log = slog.Default()
	}
	if now == nil {
		now = time.Now
	}
	return &Registry{store: store, bus: bus, log: log, now: now, presence: map[string]*presence{}, started: now()}
}

// ValidateNameEnv contrôle le nom et l'environnement d'un enregistrement. Toute valeur hors règle donne ErrInvalid.
func ValidateNameEnv(name, environment string) error {
	if !validName.MatchString(name) || !validEnvironments[environment] {
		return ErrInvalid
	}
	return nil
}

// ValidateAgentInfo borne les données rapportées par un agent. Une valeur hors bornes donne ErrInvalid.
func ValidateAgentInfo(info AgentInfo) error {
	if len(info.KubeVersion) > maxFieldLen || len(info.AgentVersion) > maxFieldLen {
		return ErrInvalid
	}
	if len(info.Nodes) > maxNodes {
		return ErrInvalid
	}
	for _, n := range info.Nodes {
		if len(n.Name) > maxFieldLen {
			return ErrInvalid
		}
	}
	if !validProfile(info.Profile) || !validBase(info.Base) || !validHealth(info.Health) || !validRepairs(info.RepairKinds, info.Repairs) {
		return ErrInvalid
	}
	return nil
}

// CreateRegistration crée un enregistrement en attente et renvoie son jeton, une seule fois.
// Seul le hachage du jeton est écrit dans la ConfigMap ; le jeton n'apparaît ni dans le journal ni dans l'événement.
func (r *Registry) CreateRegistration(ctx context.Context, actor, name, environment string) (Created, error) {
	if err := ValidateNameEnv(name, environment); err != nil {
		return Created{}, err
	}
	token, err := newToken()
	if err != nil {
		return Created{}, err
	}
	id, err := newID()
	if err != nil {
		return Created{}, err
	}

	r.mu.Lock()
	defer r.mu.Unlock()
	cm, st, err := r.store.load(ctx)
	if err != nil {
		return Created{}, err
	}
	now := r.now()
	reg := Registration{
		ID:          id,
		Name:        name,
		Environment: environment,
		TokenHash:   hashToken(token),
		ExpiresAt:   now.Add(RegistrationTTL),
	}
	st.Registrations = append(st.Registrations, reg)
	if err := r.store.save(ctx, cm, st, now); err != nil {
		return Created{}, err
	}

	r.log.Info("cluster registration created", "registrationId", id, "cluster", name, "environment", environment, "actor", actor)
	r.publish(events.SourceConsole, events.SeverityInfo, name,
		fmt.Sprintf("registration of cluster %q (%s) created (by %s), token valid 1 h", name, environment, actor))
	return Created{RegistrationID: id, Token: token, ExpiresAt: reg.ExpiresAt}, nil
}

// Exchange consomme un jeton d'enregistrement et crée le cluster. Il renvoie l'identifiant du cluster et son jeton d'agent,
// une seule fois. Un jeton inconnu, expiré ou déjà utilisé donne ErrUnauthorized, sans autre détail.
func (r *Registry) Exchange(ctx context.Context, token string, info AgentInfo) (clusterID, agentToken string, err error) {
	if token == "" {
		return "", "", ErrUnauthorized
	}
	if err := ValidateAgentInfo(info); err != nil {
		return "", "", err
	}
	agentToken, err = newToken()
	if err != nil {
		return "", "", err
	}
	clusterID, err = newID()
	if err != nil {
		return "", "", err
	}

	r.mu.Lock()
	defer r.mu.Unlock()
	cm, st, err := r.store.load(ctx)
	if err != nil {
		return "", "", err
	}
	now := r.now()
	hash := hashToken(token)
	idx := -1
	for i, reg := range st.Registrations {
		// Toutes les entrées sont comparées, sans sortie anticipée : le temps de réponse ne révèle pas la position.
		if subtle.ConstantTimeCompare([]byte(reg.TokenHash), []byte(hash)) == 1 && !reg.Used && now.Before(reg.ExpiresAt) {
			idx = i
		}
	}
	if idx < 0 {
		return "", "", ErrUnauthorized
	}

	reg := st.Registrations[idx]
	st.Registrations[idx].Used = true
	cluster := Cluster{
		ID:          clusterID,
		Name:        reg.Name,
		Environment: reg.Environment,
		TokenHash:   hashToken(agentToken),
		CreatedAt:   now,
	}
	st.Clusters = append(st.Clusters, cluster)
	// Une écriture refusée ne consomme pas le jeton : l'agent pourra réessayer. Le jeton d'agent est alors jeté.
	if err := r.store.save(ctx, cm, st, now); err != nil {
		return "", "", err
	}

	r.presence[clusterID] = &presence{name: cluster.Name, info: info}
	r.log.Info("agent registered", "cluster", cluster.Name, "clusterId", clusterID)
	r.publish(events.SourceAgent, events.SeverityInfo, cluster.Name,
		fmt.Sprintf("cluster %q registered", cluster.Name))
	return clusterID, agentToken, nil
}

// Authenticate renvoie le cluster dont le jeton d'agent est token. Un jeton inconnu donne ErrUnauthorized.
func (r *Registry) Authenticate(ctx context.Context, token string) (Cluster, error) {
	if token == "" {
		return Cluster{}, ErrUnauthorized
	}
	_, st, err := r.store.load(ctx)
	if err != nil {
		return Cluster{}, err
	}
	hash := hashToken(token)
	var found *Cluster
	for i := range st.Clusters {
		if subtle.ConstantTimeCompare([]byte(st.Clusters[i].TokenHash), []byte(hash)) == 1 {
			found = &st.Clusters[i]
		}
	}
	if found == nil {
		return Cluster{}, ErrUnauthorized
	}
	return *found, nil
}

// Heartbeat enregistre un message de vie reçu d'un agent authentifié : l'horodatage et les données du cluster.
// Un cluster qui n'était pas connecté passe à « connecté » et un événement est publié.
func (r *Registry) Heartbeat(cluster Cluster, info AgentInfo) error {
	if err := ValidateAgentInfo(info); err != nil {
		return err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	p := r.presence[cluster.ID]
	if p == nil {
		p = &presence{name: cluster.Name}
		r.presence[cluster.ID] = p
	}
	p.name = cluster.Name
	p.lastSeen = r.now()
	// Un battement sans profil garde le dernier connu : l'agent ne le relit que toutes les 10 min.
	if info.Profile == nil {
		info.Profile = p.info.Profile
	}
	p.info = info
	if p.reported != StatusConnected {
		p.reported = StatusConnected
		r.publish(events.SourceAgent, events.SeverityInfo, cluster.Name,
			fmt.Sprintf("cluster %q connected", cluster.Name))
	}
	if r.bus != nil {
		for _, ev := range healthEvents(cluster.Name, &p.health, info.Health, r.started) {
			r.bus.Publish(ev)
		}
		if p.attention == nil {
			p.attention = map[string]bool{}
		}
		for _, ev := range serviceEvents(cluster.Name, p.attention, info.Base) {
			r.bus.Publish(ev)
		}
		if p.updates == nil {
			p.updates = map[string]ModuleUpdate{}
		}
		for _, ev := range updateEvents(cluster.Name, p.updates, info.Base) {
			r.bus.Publish(ev)
		}
		if p.asleep == nil {
			p.asleep = map[string]bool{}
		}
		for _, ev := range standbyEvents(cluster.Name, p.asleep, info.Base) {
			r.bus.Publish(ev)
		}
	}
	return nil
}

// Sweep publie l'injoignabilité des clusters dont le dernier message de vie a OfflineAfter ou plus.
// Un événement n'est publié qu'au passage d'un état à l'autre, pas à chaque contrôle.
func (r *Registry) Sweep() {
	r.mu.Lock()
	defer r.mu.Unlock()
	now := r.now()
	for _, p := range r.presence {
		if p.reported != StatusConnected || statusAt(p, now) == StatusConnected {
			continue
		}
		p.reported = StatusUnreachable
		r.log.Warn("cluster injoignable", "cluster", p.name, "depuis", p.lastSeen.UTC().Format(time.RFC3339))
		r.publish(events.SourceAgent, events.SeverityWarning, p.name,
			fmt.Sprintf("cluster %q unreachable since %s", p.name, p.lastSeen.UTC().Format(time.RFC3339)))
	}
}

// Run exécute Sweep à intervalle régulier jusqu'à l'annulation de ctx.
func (r *Registry) Run(ctx context.Context) {
	ticker := time.NewTicker(sweepInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			r.Sweep()
		}
	}
}

// List renvoie les clusters enregistrés avec leur état courant.
func (r *Registry) List(ctx context.Context) ([]View, error) {
	_, st, err := r.store.load(ctx)
	if err != nil {
		return nil, err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	now := r.now()
	out := make([]View, 0, len(st.Clusters))
	for _, c := range st.Clusters {
		v := View{ID: c.ID, Installed: c.Installed, Name: c.Name, Environment: c.Environment, Status: StatusPending, Nodes: []NodeStatus{},
			Current: r.local != "" && c.Name == r.local}
		if p := r.presence[c.ID]; p != nil {
			v.Status = statusAt(p, now)
			v.KubeVersion = p.info.KubeVersion
			v.AgentVersion = p.info.AgentVersion
			v.Profile = p.info.Profile
			v.Supervision = p.info.Supervision
			if p.info.Base != nil {
				base := *p.info.Base
				base.Catalog = base.CatalogOrLegacy()
				v.Base = &base
			}
			if p.info.Nodes != nil {
				v.Nodes = p.info.Nodes
			}
			if !p.lastSeen.IsZero() {
				seen := p.lastSeen.UTC().Truncate(time.Second)
				v.LastSeen = &seen
			}
		}
		out = append(out, v)
	}
	return out, nil
}

// BaseReady indique si la plateforme est installée : le socle d'un cluster connecté est utilisable (phase done, ou
// modules rapportés sans phase après un redémarrage de l'agent, et chaque module sain), ou l'a déjà été.
// Pourquoi le retenir : un service qui redémarre, ou en panne, doit se voir dans la console, pas ramener à l'installation.
func (r *Registry) BaseReady(ctx context.Context) (bool, error) {
	views, err := r.List(ctx)
	if err != nil {
		return false, err
	}
	for _, v := range views {
		if v.Installed {
			return true, nil
		}
	}
	for _, v := range views {
		if v.Status == StatusConnected && baseOperational(v.Base) {
			if err := r.markInstalled(ctx, v.ID); err != nil {
				r.log.Warn("installation not recorded, retried at the next reading", "cluster", v.Name, "err", err)
			}
			return true, nil
		}
	}
	return false, nil
}

// markInstalled retient que le socle du cluster a été sain.
func (r *Registry) markInstalled(ctx context.Context, id string) error {
	cm, st, err := r.store.load(ctx)
	if err != nil {
		return err
	}
	for i := range st.Clusters {
		if st.Clusters[i].ID == id {
			st.Clusters[i].Installed = true
			return r.store.save(ctx, cm, st, r.now())
		}
	}
	return nil
}

// Connected indique si au moins un cluster enregistré est connecté, ou l'a été avec un socle sain. Sert à /api/setup.
func (r *Registry) Connected(ctx context.Context) (bool, error) {
	views, err := r.List(ctx)
	if err != nil {
		return false, err
	}
	for _, v := range views {
		if v.Status == StatusConnected || v.Installed {
			return true, nil
		}
	}
	return false, nil
}

// statusAt calcule l'état d'un agent à l'instant de r.now. Appelée sous r.mu.
func statusAt(p *presence, now time.Time) string {
	if p.lastSeen.IsZero() {
		return StatusPending
	}
	if now.Sub(p.lastSeen) < OfflineAfter {
		return StatusConnected
	}
	return StatusUnreachable
}

// publish envoie un événement « cluster ». Les messages ne contiennent jamais de jeton.
func (r *Registry) publish(source string, sev events.Severity, subject, msg string) {
	if r.bus == nil {
		return
	}
	r.bus.Publish(events.Event{
		Source:   source,
		Kind:     events.KindCluster,
		Severity: sev,
		Subject:  subject,
		Message:  msg,
	})
}

// baseOperational : au moins un module, tous sains et synchronisés par Argo CD (ou installés hors devzone).
// Pourquoi tous : la console ne s'ouvre pas sur un service encore en démarrage.
func baseOperational(b *Base) bool {
	if b == nil || len(b.Modules) == 0 || (b.Phase != "done" && b.Phase != "") {
		return false
	}
	for _, m := range b.Modules {
		if m.Health != "Healthy" || (m.Sync != "Synced" && m.Sync != "External") {
			return false
		}
	}
	return true
}
