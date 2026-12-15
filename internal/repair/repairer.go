package repair

import (
	"context"
	"log/slog"
	"time"

	"github.com/SimBienvenueHoulBoumi/devzone-sentinel/internal/config"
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
}

// NewRepairer creates a Repairer.
func NewRepairer(store *watch.Store, history *History, restarter Restarter, recorder EventRecorder, cfg config.Config, ownNamespace string) *Repairer {
	return &Repairer{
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
	case ActionRestart:
		if r.cfg.DryRun {
			r.history.Add(Entry{Time: now, Key: s.Key, Action: ActionRestart, Reason: d.Reason, Result: "dry-run", DryRun: true})
			r.log.Info("dry-run: would restart app", "kind", s.Key.Kind, "namespace", s.Key.Namespace, "name", s.Key.Name, "reason", d.Reason)
			return
		}
		err := r.restarter.Restart(ctx, s.Key, now)
		if err != nil {
			r.history.Add(Entry{Time: now, Key: s.Key, Action: ActionRestart, Reason: d.Reason, Result: "error: " + err.Error()})
			r.log.Error("restart failed", "kind", s.Key.Kind, "namespace", s.Key.Namespace, "name", s.Key.Name, "reason", d.Reason, "err", err)
			if r.recorder != nil {
				r.recorder.Event(s.Key, "Warning", "SentinelRestartFailed", "restart failed: "+err.Error())
			}
			return
		}
		r.history.Add(Entry{Time: now, Key: s.Key, Action: ActionRestart, Reason: d.Reason, Result: "ok"})
		r.log.Info("restarted app", "kind", s.Key.Kind, "namespace", s.Key.Namespace, "name", s.Key.Name, "reason", d.Reason)
		if r.recorder != nil {
			r.recorder.Event(s.Key, "Normal", "SentinelRestart", "restarted app: "+d.Reason)
		}
	}
}
