package repair

import (
	"context"
	"log/slog"
	"sync/atomic"
	"time"

	"github.com/SimBienvenueHoulBoumi/devzone-sentinel/internal/config"
	"github.com/SimBienvenueHoulBoumi/devzone-sentinel/internal/events"
	"github.com/SimBienvenueHoulBoumi/devzone-sentinel/internal/watch"
)

// EventRecorder records a Kubernetes event for an application object.
type EventRecorder interface {
	Event(key watch.AppKey, eventType, reason, message string)
}

// Repairer applies repair decisions based on watched state.
type Repairer struct {
	store        *watch.Store
	history      *History
	restarter    Restarter
	recorder     EventRecorder
	cfg          config.Config
	ownNamespace string
	now          func() time.Time
	interval     time.Duration
	log          *slog.Logger
	// events reçoit chaque action avec son résultat ; nil désactive la publication.
	events events.Publisher
	// dryRun est lu à chaque décision : il peut basculer à chaud (réglage repair.mode).
	dryRun atomic.Bool
}

// SetDryRun bascule le mode prudent à chaud : la décision suivante en tient compte, sans redémarrage.
// Pourquoi atomique : le rechargement des réglages et la boucle de réparation tournent dans des goroutines distinctes.
func (r *Repairer) SetDryRun(dryRun bool) {
	r.dryRun.Store(dryRun)
}

// DryRun indique si le mode prudent est actif (aucune mutation du cluster).
func (r *Repairer) DryRun() bool {
	return r.dryRun.Load()
}

// WithEvents branche le bus d'événements pour publier les actions et leurs résultats.
// Pourquoi un setter : NewRepairer garde sa signature, utilisée par les tests existants.
func (r *Repairer) WithEvents(p events.Publisher) *Repairer {
	r.events = p
	return r
}

// publish envoie une action de réparation au bus. Un bus absent ne fait rien.
// Pourquoi séparer : chaque branche de handle publie avec le même sujet et la même source.
func (r *Repairer) publish(key watch.AppKey, sev events.Severity, msg string) {
	if r.events == nil {
		return
	}
	r.events.Publish(events.Event{
		Source:   events.SourceSentinel,
		Kind:     events.KindRepair,
		Severity: sev,
		Subject:  key.Namespace + "/" + key.Name,
		Message:  msg,
	})
}

// NewRepairer creates a Repairer.
func NewRepairer(store *watch.Store, history *History, restarter Restarter, recorder EventRecorder, cfg config.Config, ownNamespace string) *Repairer {
	r := &Repairer{
		store:        store,
		history:      history,
		restarter:    restarter,
		recorder:     recorder,
		cfg:          cfg,
		ownNamespace: ownNamespace,
		now:          time.Now,
		interval:     time.Minute,
		log:          slog.Default(),
	}
	r.dryRun.Store(cfg.DryRun)
	return r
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

// CheckAll evaluates all known apps (periodic pass for threshold crossings).
func (r *Repairer) CheckAll(ctx context.Context) {
	for _, s := range r.store.Snapshot() {
		r.handle(ctx, s)
	}
}

func (r *Repairer) handle(ctx context.Context, s watch.AppState) {
	now := r.now()
	d := Decide(s, r.history, now, r.cfg, r.ownNamespace)
	switch d.Action {
	case ActionNone:
		return
	case ActionGiveUp:
		r.history.Add(Entry{Time: now, Key: s.Key, Action: ActionGiveUp, Reason: d.Reason, Result: "abandoned"})
		r.log.Warn("app abandoned (quota exceeded)", "kind", s.Key.Kind, "namespace", s.Key.Namespace, "name", s.Key.Name, "reason", d.Reason)
		if r.recorder != nil {
			r.recorder.Event(s.Key, "Warning", "SentinelGaveUp", "repair quota exceeded, app abandoned until healthy")
		}
		r.publish(s.Key, events.SeverityWarning, "réparation abandonnée : quota atteint ("+d.Reason+")")
	case ActionRestart:
		if r.dryRun.Load() {
			r.history.Add(Entry{Time: now, Key: s.Key, Action: ActionRestart, Reason: d.Reason, Result: "dry-run", DryRun: true})
			r.log.Info("dry-run: would restart app", "kind", s.Key.Kind, "namespace", s.Key.Namespace, "name", s.Key.Name, "reason", d.Reason)
			r.publish(s.Key, events.SeverityInfo, "dry-run : redémarrage simulé ("+d.Reason+")")
			return
		}
		err := r.restarter.Restart(ctx, s.Key, now)
		if err != nil {
			r.history.Add(Entry{Time: now, Key: s.Key, Action: ActionRestart, Reason: d.Reason, Result: "error: " + err.Error()})
			r.log.Error("restart failed", "kind", s.Key.Kind, "namespace", s.Key.Namespace, "name", s.Key.Name, "reason", d.Reason, "err", err)
			if r.recorder != nil {
				r.recorder.Event(s.Key, "Warning", "SentinelRestartFailed", "restart failed: "+err.Error())
			}
			r.publish(s.Key, events.SeverityWarning, "redémarrage en échec ("+d.Reason+") : "+err.Error())
			return
		}
		r.history.Add(Entry{Time: now, Key: s.Key, Action: ActionRestart, Reason: d.Reason, Result: "ok"})
		r.log.Info("restarted app", "kind", s.Key.Kind, "namespace", s.Key.Namespace, "name", s.Key.Name, "reason", d.Reason)
		if r.recorder != nil {
			r.recorder.Event(s.Key, "Normal", "SentinelRestart", "restarted app: "+d.Reason)
		}
		r.publish(s.Key, events.SeverityInfo, "application redémarrée ("+d.Reason+")")
	}
}
