package repair

import (
	"context"
	"errors"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/SimBienvenueHoulBoumi/devzone-sentinel/internal/config"
	"github.com/SimBienvenueHoulBoumi/devzone-sentinel/internal/events"
	"github.com/SimBienvenueHoulBoumi/devzone-sentinel/internal/watch"
)

// EventRecorder records a Kubernetes event for an application object.
type EventRecorder interface {
	Event(key watch.AppKey, eventType, reason, message string)
}

// Mode de réparation (réglage repair.mode).
type Mode string

const (
	ModeOff    Mode = "off"
	ModeDryRun Mode = "dry-run"
	ModeActive Mode = "active"
)

// agentStateFor : durée de vie de l'état de l'agent, lu à chaque changement d'une charge.
const agentStateFor = 10 * time.Second

// Un cluster qui étouffe ne répond plus : sans limite, la boucle et la page Santé attendraient avec lui.
const (
	// readFor borne la lecture de l'état de l'agent, et l'ensemble des questions de droits d'une réponse.
	readFor = 3 * time.Second
	// actFor borne une action ; l'agent a déjà 20 secondes pour répondre.
	actFor = 30 * time.Second
)

// Repairer suit les incidents, décide des réparations et vérifie leur résultat.
type Repairer struct {
	store        *watch.Store
	history      *History
	restarter    Restarter
	recorder     EventRecorder
	cfg          config.Config
	ownNamespace string
	// identityNamespace : tant que l'identité (Zitadel) est en panne, elle seule est réparée ; vide désactive la règle.
	identityNamespace string
	// agent agit sur le cluster de la console ; nil sans agent (installation directe).
	agent    Agent
	now      func() time.Time
	readFor  time.Duration
	interval time.Duration
	log      *slog.Logger
	// events reçoit chaque action avec son résultat ; nil désactive la publication.
	events events.Publisher

	mu        sync.Mutex
	mode      Mode
	incidents map[watch.AppKey]*incident
	// failure : panne générale en cours, nil sinon.
	failure *GeneralFailure

	stateMu sync.Mutex
	state   AgentState
	stateAt time.Time
}

// GeneralFailure : panne qui dépasse un service ; aucune action automatique tant qu'elle dure.
type GeneralFailure struct {
	// Reason : node_not_ready ou many_failures.
	Reason string    `json:"reason"`
	Detail string    `json:"detail"`
	Since  time.Time `json:"since"`
}

// NewRepairer creates a Repairer.
func NewRepairer(store *watch.Store, history *History, restarter Restarter, recorder EventRecorder, cfg config.Config, ownNamespace string) *Repairer {
	r := &Repairer{
		store: store, history: history, restarter: restarter, recorder: recorder, cfg: cfg, ownNamespace: ownNamespace,
		now: time.Now, interval: time.Minute, readFor: readFor, log: slog.Default(), mode: ModeActive, incidents: map[watch.AppKey]*incident{},
	}
	if cfg.DryRun {
		r.mode = ModeDryRun
	}
	return r
}

// SetMode change le mode à chaud : la décision suivante en tient compte. Une valeur inconnue vaut dry-run.
func (r *Repairer) SetMode(m Mode) {
	if m != ModeOff && m != ModeActive {
		m = ModeDryRun
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.mode = m
}

// Mode renvoie le mode en cours.
func (r *Repairer) Mode() Mode {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.mode
}

// WithEvents branche le bus d'événements pour publier les actions et leurs résultats.
func (r *Repairer) WithEvents(p events.Publisher) *Repairer {
	r.events = p
	return r
}

// WithAgent confie les réparations à l'agent du cluster de la console.
func (r *Repairer) WithAgent(a Agent) *Repairer {
	r.agent = a
	return r
}

// WithIdentityNamespace nomme le namespace de Zitadel.
func (r *Repairer) WithIdentityNamespace(ns string) *Repairer {
	r.identityNamespace = ns
	return r
}

func (r *Repairer) publish(key watch.AppKey, sev events.Severity, msg string) {
	r.publishFor(subject(key), sev, msg)
}

func (r *Repairer) publishFor(subject string, sev events.Severity, msg string) {
	if r.events == nil {
		return
	}
	r.events.Publish(events.Event{Source: events.SourceSentinel, Kind: events.KindRepair, Severity: sev, Subject: subject, Message: msg})
}

// record pose un événement Kubernetes sur la charge ; un module ou un nœud n'en a pas.
func (r *Repairer) record(key watch.AppKey, eventType, reason, msg string) {
	if r.recorder != nil && key.Kind != KindModule && key.Kind != KindNode {
		r.recorder.Event(key, eventType, reason, msg)
	}
}

// Run consumes state transitions and periodically rechecks all apps.
func (r *Repairer) Run(ctx context.Context, transitions <-chan watch.AppState) {
	ticker := time.NewTicker(r.interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case s, ok := <-transitions:
			if !ok {
				return
			}
			r.handle(ctx, s)
		case <-ticker.C:
			r.CheckAll(ctx)
		}
	}
}

// agentState lit l'état de l'agent, au plus une fois toutes les agentStateFor.
func (r *Repairer) agentState(ctx context.Context) AgentState {
	if r.agent == nil {
		return AgentState{}
	}
	r.stateMu.Lock()
	defer r.stateMu.Unlock()
	if now := r.now(); r.stateAt.IsZero() || now.Sub(r.stateAt) >= agentStateFor {
		// WithoutCancel : une page fermée pendant la lecture ne doit pas faire passer l'agent pour déconnecté.
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), r.readFor)
		st, err := r.agent.State(ctx)
		cancel()
		if err != nil {
			r.log.Warn("agent state unreadable", "err", err)
			st = AgentState{}
		}
		r.state, r.stateAt = st, now
	}
	return r.state
}

// CheckAll observe toutes les cibles, vérifie les réparations en cours puis décide pour chaque incident.
func (r *Repairer) CheckAll(ctx context.Context) {
	st := r.agentState(ctx)
	now := r.now()
	r.mu.Lock()
	present := map[watch.AppKey]bool{}
	for _, s := range r.store.Snapshot() {
		present[s.Key] = true
		r.observe(s, causeOf(s), now)
	}
	for key, inc := range r.incidents {
		if key.Kind == KindModule || key.Kind == KindNode || present[key] {
			continue
		}
		if a := inc.attempt; a != nil && a.State == AttemptRunning {
			r.history.setResult(attemptID(inc, a), "deleted")
		}
		delete(r.incidents, key)
	}
	r.observeCluster(st, now)
	keys := []watch.AppKey{}
	for _, inc := range r.sorted() {
		r.verify(inc, st, now)
		keys = append(keys, inc.state.Key)
	}
	r.trackFailure(st, now)
	r.mu.Unlock()
	for _, key := range keys {
		r.decide(ctx, key, st)
	}
}

// observeCluster suit les modules et les disques rapportés par l'agent. Agent muet : rien n'est conclu.
func (r *Repairer) observeCluster(st AgentState, now time.Time) {
	if !st.Connected {
		return
	}
	seen := map[watch.AppKey]bool{}
	for _, m := range st.Modules {
		key := watch.AppKey{Kind: KindModule, Name: m.Name}
		seen[key] = true
		switch {
		case st.Installing:
		case m.Sync == "OutOfSync":
			r.observe(watch.AppState{Key: key, Reason: m.Sync, Since: now}, CauseOutOfSync, now)
		case m.Sync == "Synced":
			r.observe(watch.AppState{Key: key, Healthy: true}, "", now)
		}
	}
	for _, node := range st.DisksFull {
		key := watch.AppKey{Kind: KindNode, Name: node}
		seen[key] = true
		r.observe(watch.AppState{Key: key, Reason: "DiskPressure", Since: now}, CauseDiskFull, now)
	}
	for key := range r.incidents {
		if (key.Kind == KindModule || key.Kind == KindNode) && !seen[key] {
			r.observe(watch.AppState{Key: key, Healthy: true}, "", now)
		}
	}
}

// verify conclut une réparation en cours : l'agent signale un échec, ou le délai est passé sans retour à la normale.
func (r *Repairer) verify(inc *incident, st AgentState, now time.Time) {
	a := inc.attempt
	if a == nil || a.State != AttemptRunning {
		return
	}
	for _, res := range st.Repairs {
		if a.agentID != "" && res.ID == a.agentID && res.State == AttemptNotRepaired {
			r.fail(inc, AttemptNotRepaired, res.Reason)
			return
		}
	}
	if now.Sub(a.At) >= checkFor && inc.healthySince.IsZero() {
		r.fail(inc, AttemptNotRepaired, "still failing after "+checkFor.String())
	}
}

// fail clôt une tentative sans succès : aucune autre action automatique pour cet incident, et une alerte.
func (r *Repairer) fail(inc *incident, state AttemptState, reason string) {
	a, key := inc.attempt, inc.state.Key
	a.State, a.Reason = state, reason
	r.log.Warn("repair without effect", "target", subject(key), "action", a.Action, "state", state, "reason", reason)
	if state == AttemptNotRepaired {
		r.history.setResult(attemptID(inc, a), string(state)+": "+reason)
		r.record(key, "Warning", "SentinelNotRepaired", describe(a.Action)+" did not help: "+reason)
		r.publish(key, events.SeverityCritical, describe(a.Action)+" did not help, no other automatic attempt: "+reason)
	}
}

// trackFailure ouvre ou ferme la panne générale, avec une seule alerte à chaque passage.
func (r *Repairer) trackFailure(st AgentState, now time.Time) {
	var found *GeneralFailure
	if st.Connected && len(st.NodesNotReady) > 0 {
		found = &GeneralFailure{Reason: "node_not_ready", Detail: strings.Join(st.NodesNotReady, ", ")}
	} else {
		n := 0
		for _, inc := range r.incidents {
			if r.massFailure(inc) {
				n++
			}
		}
		if n > 0 {
			found = &GeneralFailure{Reason: "many_failures", Detail: strconv.Itoa(n)}
		}
	}
	switch {
	case found != nil && r.failure == nil:
		found.Since = now.UTC()
		r.failure = found
		r.publishFor("cluster", events.SeverityCritical, "general failure ("+found.Reason+": "+found.Detail+"), automatic repairs on hold")
	case found == nil && r.failure != nil:
		r.failure = nil
		r.publishFor("cluster", events.SeverityInfo, "general failure over, automatic repairs resumed")
	case found != nil:
		found.Since = r.failure.Since
		r.failure = found
	}
}

// Raisons d'attente d'une action automatique.
const (
	HeldGeneralFailure = "general_failure"
	HeldIdentityDown   = "identity_down"
)

// held dit pourquoi une action automatique attend ; vide si rien ne la retient. Appelée sous r.mu.
func (r *Repairer) held(inc *incident) string {
	if r.failure != nil && r.failure.Reason == "node_not_ready" || r.massFailure(inc) {
		return HeldGeneralFailure
	}
	if r.identityNamespace == "" || inc.state.Key.Namespace == r.identityNamespace {
		return ""
	}
	for key := range r.incidents {
		if key.Namespace == r.identityNamespace {
			return HeldIdentityDown
		}
	}
	return ""
}

func (r *Repairer) handle(ctx context.Context, s watch.AppState) {
	st := r.agentState(ctx)
	r.mu.Lock()
	inc := r.observe(s, causeOf(s), r.now())
	r.mu.Unlock()
	if inc != nil {
		r.decide(ctx, s.Key, st)
	}
}

// decide applique la règle à un incident : rien, une proposition, une simulation ou une réparation automatique.
func (r *Repairer) decide(ctx context.Context, key watch.AppKey, st AgentState) {
	now := r.now()
	r.mu.Lock()
	inc := r.incidents[key]
	if inc == nil || !inc.healthySince.IsZero() || inc.attempt != nil || r.mode == ModeOff {
		r.mu.Unlock()
		return
	}
	// Pourquoi startedAt : l'état change à chaque relance d'un pod qui plante, l'incident non.
	s := inc.state
	s.Since = inc.startedAt
	// La console n'est jamais réparée sans accord, mais sa panne est proposée comme les autres (d'où le nom vide).
	own := r.ownNamespace != "" && key.Namespace == r.ownNamespace
	d := Decide(s, r.history, now, r.cfg, "")
	p := r.planFor(inc.cause, key)
	switch {
	case d.Action == ActionNone:
	case d.Action == ActionGiveUp:
		r.history.Add(Entry{Time: now, Key: key, Action: ActionGiveUp, Reason: d.Reason, Result: "abandoned", Author: AuthorAutomatic})
		r.log.Warn("app abandoned (quota exceeded)", "target", subject(key), "reason", d.Reason)
		r.record(key, "Warning", "SentinelGaveUp", "repair quota exceeded, app abandoned until healthy")
		r.publish(key, events.SeverityWarning, "repair given up: quota reached ("+d.Reason+")")
	case p.action == "":
		if !inc.proposed {
			inc.proposed = true
			r.publish(key, events.SeverityWarning, "no repair possible, manual work needed ("+string(inc.cause)+")")
		}
	case !p.automatic || own:
		if !inc.proposed {
			inc.proposed = true
			r.publish(key, events.SeverityWarning, "repair proposed, waiting for an approval: "+describe(p.action)+" ("+string(inc.cause)+")")
		}
	case r.held(inc) != "":
	case r.mode == ModeDryRun:
		if !inc.simulated {
			inc.simulated = true
			r.history.Add(Entry{Time: now, Key: key, Action: p.action, Reason: d.Reason, Result: "dry-run", DryRun: true, Author: AuthorAutomatic})
			r.log.Info("dry-run: repair simulated", "target", subject(key), "action", p.action, "reason", d.Reason)
			r.publish(key, events.SeverityInfo, "dry-run: "+describe(p.action)+" simulated ("+d.Reason+")")
		}
	default:
		r.mu.Unlock()
		if reason := r.unavailable(ctx, st, p.action, key); reason != "" {
			r.noteUnavailable(key, p.action, reason)
			return
		}
		_ = r.start(ctx, inc, p.action, AuthorAutomatic, st)
		return
	}
	r.mu.Unlock()
}

// noteUnavailable signale une fois par incident une réparation qui ne peut pas partir ; elle sera retentée.
func (r *Repairer) noteUnavailable(key watch.AppKey, a Action, reason string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if inc := r.incidents[key]; inc != nil && !inc.proposed {
		inc.proposed = true
		r.publish(key, events.SeverityWarning, describe(a)+" is needed but unavailable: "+reason)
	}
}

// canRestart : la sentinelle peut redémarrer elle-même la charge.
func (r *Repairer) canRestart(ctx context.Context, key watch.AppKey) bool {
	ctx, cancel := context.WithTimeout(ctx, r.readFor)
	defer cancel()
	if key.Kind == KindModule || key.Kind == KindNode {
		return false
	}
	c, ok := r.restarter.(interface {
		CanRestart(ctx context.Context, key watch.AppKey) bool
	})
	return !ok || c.CanRestart(ctx, key)
}

// unavailable dit pourquoi ni l'agent ni la sentinelle ne peuvent agir ; vide si l'un des deux le peut.
func (r *Repairer) unavailable(ctx context.Context, st AgentState, a Action, key watch.AppKey) string {
	reason := st.unavailable(a)
	if reason != "" && a == ActionRestart && r.canRestart(ctx, key) {
		return ""
	}
	return reason
}

// UnavailableError : l'action ne peut pas être exécutée, avec sa raison.
type UnavailableError struct{ Reason string }

func (e *UnavailableError) Error() string { return "repair unavailable: " + e.Reason }

// execute confie l'action à l'agent ; ce qu'il n'a pas installé est redémarré par la sentinelle si elle en a le droit.
func (r *Repairer) execute(ctx context.Context, st AgentState, a Action, key watch.AppKey, author string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, actFor)
	defer cancel()
	reason := st.unavailable(a)
	if reason == "" {
		id, err := r.agent.Repair(ctx, params(a, key), author)
		if !errors.Is(err, ErrInvalidTarget) {
			return id, err
		}
		reason = UnavailableNotInstalled
	}
	if a == ActionRestart && r.canRestart(ctx, key) {
		return "", r.restarter.Restart(ctx, key, r.now())
	}
	return "", &UnavailableError{Reason: reason}
}

// start lance une réparation et note sa tentative ; son résultat est lu ensuite sur le cluster (verify, close).
func (r *Repairer) start(ctx context.Context, inc *incident, action Action, author string, st AgentState) error {
	now := r.now()
	r.mu.Lock()
	if a := inc.attempt; a != nil && (a.State == AttemptRunning || author == AuthorAutomatic) || author != AuthorAutomatic && inc.byHand {
		r.mu.Unlock()
		return ErrAlreadyApplied
	}
	previous := inc.attempt
	a := &Attempt{Action: action, Author: author, At: now.UTC(), State: AttemptRunning}
	inc.attempt, inc.byHand = a, inc.byHand || author != AuthorAutomatic
	key, reason := inc.state.Key, inc.state.Reason
	r.mu.Unlock()

	// Hors du verrou : la réponse de l'agent peut prendre plusieurs secondes.
	id, err := r.execute(ctx, st, action, key, author)

	r.mu.Lock()
	defer r.mu.Unlock()
	if errors.Is(err, ErrBusy) {
		inc.attempt = previous
		if author != AuthorAutomatic {
			inc.byHand = false
		}
		return err
	}
	entry := Entry{Time: now, Key: key, Action: action, Reason: reason, Author: author, id: attemptID(inc, a)}
	if err != nil && !errors.Is(err, ErrNoAnswer) {
		entry.Result = "error: " + err.Error()
		r.history.Add(entry)
		r.fail(inc, AttemptRefused, err.Error())
		r.record(key, "Warning", "SentinelRestartFailed", describe(action)+" failed: "+err.Error())
		r.publish(key, events.SeverityWarning, describe(action)+" failed ("+reason+"): "+err.Error())
		return err
	}
	a.agentID = id
	entry.Result = "ok"
	r.history.Add(entry)
	r.log.Info("repair started", "target", subject(key), "action", action, "reason", reason, "author", author)
	r.record(key, "Normal", "SentinelRestart", describe(action)+" started: "+reason)
	r.publish(key, events.SeverityInfo, describe(action)+" started ("+reason+"), by "+author)
	return nil
}
