package repair

import (
	"testing"
	"time"

	"github.com/SimBienvenueHoulBoumi/devzone-sentinel/internal/config"
	"github.com/SimBienvenueHoulBoumi/devzone-sentinel/internal/watch"
)

func testCfg() config.Config {
	return config.Config{NotReadyAfter: 10 * time.Minute, RepairAfter: 10 * time.Minute, RepairMaxPerHour: 3}
}

func TestDecideExclusions(t *testing.T) {
	cfg := testCfg()
	now := time.Date(2026, 1, 1, 1, 0, 0, 0, time.UTC)
	bad := watch.AppState{Key: watch.AppKey{Kind: watch.KindDeployment, Namespace: "ns", Name: "app"}, Healthy: false, Reason: watch.ReasonNotReady, Since: now.Add(-20 * time.Minute)}

	tests := []struct {
		name string
		s    watch.AppState
		own  string
	}{
		{name: "kube-system", s: withNS(bad, "kube-system")},
		{name: "kube-public", s: withNS(bad, "kube-public")},
		{name: "kube-node-lease", s: withNS(bad, "kube-node-lease")},
		{name: "argocd", s: withNS(bad, "argocd")},
		{name: "own namespace", s: withNS(bad, "sentinel-ns"), own: "sentinel-ns"},
		{name: "daemonset", s: func() watch.AppState { x := bad; x.Key.Kind = watch.KindDaemonSet; return x }()},
		{name: "cnpg pod label", s: func() watch.AppState { x := bad; x.PodLabels = map[string]string{"cnpg.io/cluster": "db"}; return x }()},
		{name: "annotation database true", s: func() watch.AppState {
			x := bad
			x.Annotations = map[string]string{"devzone.sentinel/database": "true"}
			return x
		}()},
		{name: "annotation repair false", s: func() watch.AppState {
			x := bad
			x.Annotations = map[string]string{"devzone.sentinel/repair": "false"}
			return x
		}()},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			d := Decide(tt.s, NewHistory(10), now, cfg, tt.own)
			if d.Action != ActionNone {
				t.Fatalf("action=%s want None", d.Action)
			}
		})
	}
}

func withNS(s watch.AppState, ns string) watch.AppState { s.Key.Namespace = ns; return s }

func TestDecideHealthyOrTooRecent(t *testing.T) {
	cfg := testCfg()
	now := time.Date(2026, 1, 1, 1, 0, 0, 0, time.UTC)
	h := NewHistory(10)

	healthy := watch.AppState{Key: watch.AppKey{Kind: watch.KindDeployment, Namespace: "ns", Name: "a"}, Healthy: true, Since: now}
	if d := Decide(healthy, h, now, cfg, ""); d.Action != ActionNone {
		t.Fatalf("healthy: got %s", d.Action)
	}

	recent := watch.AppState{Key: watch.AppKey{Kind: watch.KindDeployment, Namespace: "ns", Name: "a"}, Healthy: false, Reason: watch.ReasonNotReady, Since: now.Add(-5 * time.Minute)}
	if d := Decide(recent, h, now, cfg, ""); d.Action != ActionNone {
		t.Fatalf("recent: got %s", d.Action)
	}
}

func TestDecideRestart(t *testing.T) {
	cfg := testCfg()
	now := time.Date(2026, 1, 1, 1, 0, 0, 0, time.UTC)
	h := NewHistory(10)
	s := watch.AppState{Key: watch.AppKey{Kind: watch.KindDeployment, Namespace: "ns", Name: "a"}, Healthy: false, Reason: watch.ReasonCrashLoopBackOff, Since: now.Add(-15 * time.Minute)}
	d := Decide(s, h, now, cfg, "")
	if d.Action != ActionRestart {
		t.Fatalf("action=%s want Restart", d.Action)
	}
}

func TestDecideGiveUpQuotaAndOncePerEpisode(t *testing.T) {
	cfg := testCfg()
	now := time.Date(2026, 1, 1, 1, 0, 0, 0, time.UTC)
	key := watch.AppKey{Kind: watch.KindDeployment, Namespace: "ns", Name: "a"}
	s := watch.AppState{Key: key, Healthy: false, Reason: watch.ReasonNotReady, Since: now.Add(-30 * time.Minute)}
	h := NewHistory(10)
	// 3 effective restarts in the last hour.
	h.Add(Entry{Time: now.Add(-50 * time.Minute), Key: key, Action: ActionRestart, Result: "ok"})
	h.Add(Entry{Time: now.Add(-40 * time.Minute), Key: key, Action: ActionRestart, Result: "ok"})
	h.Add(Entry{Time: now.Add(-20 * time.Minute), Key: key, Action: ActionRestart, Result: "ok"})

	d := Decide(s, h, now, cfg, "")
	if d.Action != ActionGiveUp {
		t.Fatalf("action=%s want GiveUp", d.Action)
	}

	// Once per episode: record GiveUp, next decide should be None.
	h.Add(Entry{Time: now, Key: key, Action: ActionGiveUp, Result: "ok"})
	d2 := Decide(s, h, now.Add(time.Minute), cfg, "")
	if d2.Action != ActionNone {
		t.Fatalf("action=%s want None after giveup recorded", d2.Action)
	}
}
