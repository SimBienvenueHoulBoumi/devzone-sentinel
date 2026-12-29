package repair

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/SimBienvenueHoulBoumi/devzone-sentinel/internal/config"
	"github.com/SimBienvenueHoulBoumi/devzone-sentinel/internal/events"
	"github.com/SimBienvenueHoulBoumi/devzone-sentinel/internal/watch"
)

type fakeAgent struct {
	st    AgentState
	err   error
	asked []string
}

func (f *fakeAgent) State(context.Context) (AgentState, error) { return f.st, nil }
func (f *fakeAgent) Repair(_ context.Context, params, author string) (string, error) {
	f.asked = append(f.asked, params+" "+author)
	return "i1", f.err
}

// limitedRestarter : la sentinelle n'a de droits que dans le namespace traefik.
type limitedRestarter struct{ fakeRestarter }

func (*limitedRestarter) CanRestart(_ context.Context, key watch.AppKey) bool {
	return key.Namespace == "traefik"
}

// bench est un moteur avec une horloge et un cluster simulés.
type bench struct {
	*Repairer
	t     *testing.T
	at    time.Time
	agent *fakeAgent
	rest  *limitedRestarter
	pub   *recordPublisher
}

func newBench(t *testing.T) *bench {
	t.Helper()
	b := &bench{t: t, at: time.Date(2026, 1, 1, 1, 0, 0, 0, time.UTC), rest: &limitedRestarter{}, pub: &recordPublisher{},
		agent: &fakeAgent{st: AgentState{Connected: true, Allowed: true, Kinds: []string{"restart", "resync"}}}}
	cfg := config.Config{RepairAfter: 10 * time.Minute, RepairMaxPerHour: 3}
	b.Repairer = NewRepairer(watch.NewStore(), NewHistory(100), b.rest, nil, cfg, "devzone-sentinel").
		WithEvents(b.pub).WithAgent(b.agent).WithIdentityNamespace("zitadel")
	b.now = func() time.Time { return b.at }
	return b
}

func app(ns, name string) watch.AppKey {
	return watch.AppKey{Kind: watch.KindDeployment, Namespace: ns, Name: name}
}

func (b *bench) set(key watch.AppKey, reason string) {
	b.store.Update(watch.AppState{Key: key, Healthy: reason == "", Reason: reason, Since: b.at})
}

// wait avance minute par minute, avec un contrôle à chaque pas, comme la boucle réelle.
func (b *bench) wait(minutes int) {
	for range minutes {
		b.at = b.at.Add(time.Minute)
		b.CheckAll(context.Background())
	}
}

func (b *bench) problem(name string) Problem {
	b.t.Helper()
	for _, p := range b.Status(context.Background()).Problems {
		if p.Name == name {
			return p
		}
	}
	b.t.Fatalf("no problem for %s", name)
	return Problem{}
}

func (b *bench) count(sev events.Severity, text string) (n int) {
	for _, e := range b.pub.all() {
		if e.Severity == sev && strings.Contains(e.Message, text) {
			n++
		}
	}
	return n
}

// Un pod qui plante en boucle paraît sain quelques secondes à chaque relance : l'incident doit continuer.
func TestACrashLoopIsOneIncident(t *testing.T) {
	b := newBench(t)
	key := app("gitlab", "web")
	for i := range 12 {
		reason := watch.ReasonCrashLoopBackOff
		if i%3 == 2 {
			reason = ""
		}
		b.set(key, reason)
		b.wait(1)
	}
	b.set(key, watch.ReasonCrashLoopBackOff)
	b.wait(1)
	want := "kind=restart;namespace=gitlab;workload=Deployment/web automatic"
	if len(b.agent.asked) != 1 || b.agent.asked[0] != want {
		t.Fatalf("asked = %v, want %q", b.agent.asked, want)
	}
}

func TestTheResultIsReadOnTheCluster(t *testing.T) {
	b := newBench(t)
	key := app("gitlab", "web")
	b.set(key, watch.ReasonNotReady)
	b.wait(11)
	if a := b.problem("web").Attempt; a == nil || a.State != AttemptRunning {
		t.Fatalf("attempt = %+v", a)
	}
	b.set(key, "")
	b.wait(1)
	if p := b.problem("web"); !p.Recovering {
		t.Error("not shown as recovering")
	}
	b.wait(3)
	if got := b.Status(context.Background()).Problems; len(got) != 0 {
		t.Fatalf("problems = %+v", got)
	}
	if e := b.history.Entries()[0]; e.Result != "repaired" || e.Author != AuthorAutomatic {
		t.Errorf("history = %+v", e)
	}
}

func TestARepairWithoutEffectIsNotRepeated(t *testing.T) {
	for name, reported := range map[string]bool{"seen by the sentinel": false, "reported by the agent": true} {
		t.Run(name, func(t *testing.T) {
			b := newBench(t)
			b.set(app("gitlab", "web"), watch.ReasonNotReady)
			b.wait(11)
			if reported {
				b.agent.st.Repairs = []AgentRepair{{ID: "other", State: AttemptNotRepaired}, {ID: "i1", State: AttemptNotRepaired, Reason: "0 of 1 ready"}}
			}
			b.wait(60)
			if len(b.agent.asked) != 1 || b.problem("web").Attempt.State != AttemptNotRepaired {
				t.Errorf("asked %v, attempt %+v", b.agent.asked, b.problem("web").Attempt)
			}
			if n := b.count(events.SeverityCritical, "did not help"); n != 1 {
				t.Errorf("%d alerts, want 1", n)
			}
			if e := b.history.Entries()[0]; !strings.HasPrefix(e.Result, "not_repaired") {
				t.Errorf("history = %+v", e)
			}
		})
	}
}

func TestAMissingImageWaitsForAnApproval(t *testing.T) {
	b := newBench(t)
	key := app("devzone-sentinel", "sentinel-web")
	for range 15 {
		b.set(key, watch.ReasonErrImagePull)
		b.wait(1)
		b.set(key, watch.ReasonImagePullBackOff)
		b.wait(1)
	}
	p := b.problem("sentinel-web")
	if p.Cause != CauseImageMissing || p.Action != ActionRollback || p.Decision != DecisionApproval || p.Unavailable != UnavailableTooOld {
		t.Errorf("problem = %+v", p)
	}
	if len(b.agent.asked)+b.rest.count() != 0 {
		t.Error("something was done without an approval")
	}
	if n := b.count(events.SeverityWarning, "waiting for an approval"); n != 1 {
		t.Errorf("%d proposals, want 1", n)
	}
	var unavailable *UnavailableError
	if err := b.Apply(context.Background(), p.ID, "ada"); !errors.As(err, &unavailable) {
		t.Errorf("apply = %v", err)
	}
	// Un agent à jour : l'accord part, une seule fois.
	b.agent.st.Kinds = append(b.agent.st.Kinds, "rollback", "set-memory")
	b.wait(1)
	if err := b.Apply(context.Background(), p.ID, "ada"); err != nil {
		t.Fatal(err)
	}
	if want := "kind=rollback;namespace=devzone-sentinel;workload=Deployment/sentinel-web ada"; len(b.agent.asked) != 1 || b.agent.asked[0] != want {
		t.Errorf("asked = %v, want %s", b.agent.asked, want)
	}
	if err := b.Apply(context.Background(), p.ID, "ada"); !errors.Is(err, ErrAlreadyApplied) {
		t.Errorf("second apply = %v", err)
	}
}

func TestWhichActionForWhichTarget(t *testing.T) {
	r := newBench(t).Repairer
	web, gitlab := app("devzone-sentinel", "sentinel-web"), watch.AppKey{Kind: watch.KindStatefulSet, Namespace: "gitlab", Name: "devzone-gitlab"}
	for _, tt := range []struct {
		cause Cause
		key   watch.AppKey
		want  Action
	}{
		{CauseImageMissing, web, ActionRollback}, {CauseOutOfMemory, web, ActionSetMemory},
		{CauseImageMissing, gitlab, ""}, {CauseOutOfMemory, gitlab, ActionSetMemory},
		{CauseImageMissing, app("devzone-sentinel", "other"), ""}, {CauseOutOfMemory, app("shop", "cart"), ""},
		{CauseDiskFull, watch.AppKey{Kind: KindNode, Name: "n1"}, ""}, {CauseCrash, app("shop", "cart"), ActionRestart},
	} {
		if got := r.planFor(tt.cause, tt.key).action; got != tt.want {
			t.Errorf("%s on %s: %q, want %q", tt.cause, tt.key.Name, got, tt.want)
		}
	}
}

func TestARefusalOfTheAgentKeepsItsReason(t *testing.T) {
	b := newBench(t)
	b.agent.st.Kinds = []string{"set-memory"}
	b.agent.err = &UnavailableError{Reason: UnavailableLimitReached}
	b.store.Update(watch.AppState{Key: app("devzone-sentinel", "sentinel"), Reason: watch.ReasonCrashLoopBackOff, Since: b.at, OutOfMemory: true})
	b.wait(1)
	var unavailable *UnavailableError
	if err := b.Apply(context.Background(), b.problem("sentinel").ID, "ada"); !errors.As(err, &unavailable) || unavailable.Reason != UnavailableLimitReached {
		t.Errorf("apply = %v", err)
	}
	if a := b.problem("sentinel").Attempt; a == nil || a.State != AttemptRefused || !strings.Contains(a.Reason, UnavailableLimitReached) {
		t.Errorf("attempt = %+v", a)
	}
}

func TestOutOfMemoryIsItsOwnCause(t *testing.T) {
	b := newBench(t)
	b.store.Update(watch.AppState{Key: app("devzone-sentinel", "sentinel-web"), Reason: watch.ReasonCrashLoopBackOff, OutOfMemory: true, Since: b.at})
	b.wait(15)
	if p := b.problem("sentinel-web"); p.Cause != CauseOutOfMemory || p.Decision != DecisionApproval || len(b.agent.asked) != 0 {
		t.Errorf("problem = %+v, asked %v", p, b.agent.asked)
	}
}

// Vu sur un vrai cluster : entre deux arrêts, le manque de mémoire se lit parfois comme un simple plantage.
func TestOutOfMemoryStaysTheCause(t *testing.T) {
	b := newBench(t)
	key := app("shop", "oom")
	for i := range 14 {
		b.store.Update(watch.AppState{Key: key, Reason: watch.ReasonCrashLoopBackOff, Since: b.at, OutOfMemory: i%3 == 0})
		b.wait(1)
	}
	if p := b.problem("oom"); p.Cause != CauseOutOfMemory || len(b.agent.asked) != 0 {
		t.Errorf("problem = %+v, asked = %v", p, b.agent.asked)
	}
	b.set(key, watch.ReasonErrImagePull)
	b.wait(1)
	if p := b.problem("oom"); p.Cause != CauseImageMissing {
		t.Errorf("cause = %s", p.Cause)
	}
}

type frozenAgent struct{}

func (frozenAgent) State(ctx context.Context) (AgentState, error) {
	<-ctx.Done()
	return AgentState{}, ctx.Err()
}
func (frozenAgent) Repair(ctx context.Context, _, _ string) (string, error) {
	<-ctx.Done()
	return "", ctx.Err()
}

type frozenRestarter struct{ fakeRestarter }

func (*frozenRestarter) CanRestart(ctx context.Context, _ watch.AppKey) bool {
	<-ctx.Done()
	return false
}

func TestAFrozenClusterDoesNotBlockTheStatus(t *testing.T) {
	b := newBench(t)
	b.readFor = 20 * time.Millisecond
	b.agent.st = AgentState{}
	for _, name := range []string{"a", "b", "c"} {
		b.set(app("shop", name), watch.ReasonNotReady)
	}
	b.wait(1)
	b.WithAgent(frozenAgent{})
	b.restarter = &frozenRestarter{}
	b.at = b.at.Add(agentStateFor)
	done := make(chan Status, 1)
	go func() { done <- b.Status(context.Background()) }()
	select {
	case st := <-done:
		if len(st.Problems) != 3 || st.AgentConnected || st.Problems[0].Unavailable != UnavailableDisconnected {
			t.Errorf("status = %+v", st)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the status waits for a cluster that does not answer")
	}
}

func TestAlertOnlyTargetsAreNeverTouched(t *testing.T) {
	b := newBench(t)
	db := watch.AppState{Key: app("gitlab", "db"), Reason: watch.ReasonNotReady, Since: b.at, PodLabels: map[string]string{"cnpg.io/cluster": "db"}}
	b.store.Update(db)
	b.set(app("argocd", "server"), watch.ReasonNotReady)
	b.wait(20)
	for _, name := range []string{"db", "server"} {
		p := b.problem(name)
		if p.Decision != DecisionAlertOnly || p.Action != "" {
			t.Errorf("%s: %+v", name, p)
		}
		if err := b.Apply(context.Background(), p.ID, "ada"); !errors.Is(err, ErrAlertOnly) {
			t.Errorf("%s: apply = %v", name, err)
		}
	}
	if len(b.agent.asked)+b.rest.count() != 0 {
		t.Error("a protected target was touched")
	}
}

func TestTheConsoleIsRepairedOnlyByHand(t *testing.T) {
	b := newBench(t)
	b.set(app("devzone-sentinel", "sentinel-web"), watch.ReasonNotReady)
	b.wait(20)
	p := b.problem("sentinel-web")
	if len(b.agent.asked) != 0 || p.Decision != DecisionApproval {
		t.Fatalf("asked %v, problem %+v", b.agent.asked, p)
	}
	if err := b.Apply(context.Background(), p.ID, "ada"); err != nil {
		t.Fatal(err)
	}
	if err := b.Apply(context.Background(), p.ID, "ada"); !errors.Is(err, ErrAlreadyApplied) {
		t.Errorf("second apply = %v", err)
	}
	if len(b.agent.asked) != 1 || !strings.HasSuffix(b.agent.asked[0], " ada") || b.history.Entries()[0].Author != "ada" {
		t.Errorf("asked %v, history %+v", b.agent.asked, b.history.Entries())
	}
}

func TestAGeneralFailureStopsAutomaticRepairs(t *testing.T) {
	b := newBench(t)
	names := []string{"a", "b", "c", "d"}
	for _, n := range names {
		b.set(app("shop", n), watch.ReasonNotReady)
	}
	b.wait(30)
	st := b.Status(context.Background())
	if len(b.agent.asked) != 0 || st.GeneralFailure == nil || st.GeneralFailure.Reason != "many_failures" || st.Problems[0].Held != HeldGeneralFailure {
		t.Fatalf("asked %v, status %+v", b.agent.asked, st)
	}
	if n := b.count(events.SeverityCritical, "general failure"); n != 1 {
		t.Errorf("%d alerts, want 1", n)
	}
	// Trois services se rétablissent seuls : le dernier est réparé.
	for _, n := range names[1:] {
		b.set(app("shop", n), "")
	}
	b.wait(5)
	if len(b.agent.asked) != 1 || b.Status(context.Background()).GeneralFailure != nil {
		t.Errorf("asked %v after the general failure", b.agent.asked)
	}
}

func TestANodeNotReadyStopsAutomaticRepairs(t *testing.T) {
	b := newBench(t)
	b.agent.st.NodesNotReady = []string{"n1"}
	b.set(app("gitlab", "web"), watch.ReasonNotReady)
	b.wait(20)
	if len(b.agent.asked) != 0 || b.problem("web").Held != HeldGeneralFailure {
		t.Errorf("asked %v", b.agent.asked)
	}
}

func TestOnlyTheIdentityIsRepairedWhileItIsDown(t *testing.T) {
	b := newBench(t)
	b.set(app("zitadel", "zitadel"), watch.ReasonNotReady)
	b.set(app("gitlab", "web"), watch.ReasonNotReady)
	b.wait(11)
	if len(b.agent.asked) != 1 || !strings.Contains(b.agent.asked[0], "namespace=zitadel") || b.problem("web").Held != HeldIdentityDown {
		t.Errorf("asked %v", b.agent.asked)
	}
}

func TestWhatTheAgentDidNotInstall(t *testing.T) {
	b := newBench(t)
	b.agent.err = ErrInvalidTarget
	b.set(app("traefik", "traefik"), watch.ReasonNotReady)
	b.set(app("shop", "cart"), watch.ReasonNotReady)
	b.wait(20)
	if b.rest.count() != 1 {
		t.Errorf("%d restarts by the sentinel, want traefik only", b.rest.count())
	}
	if a := b.problem("cart").Attempt; a == nil || a.State != AttemptRefused || !strings.Contains(a.Reason, UnavailableNotInstalled) {
		t.Errorf("attempt = %+v", a)
	}
}

func TestABusyAgentIsAskedAgain(t *testing.T) {
	b := newBench(t)
	b.agent.err = ErrBusy
	b.set(app("gitlab", "web"), watch.ReasonNotReady)
	b.wait(12)
	if len(b.agent.asked) < 2 || len(b.history.Entries()) != 0 || b.problem("web").Attempt != nil {
		t.Errorf("asked %v, history %v", b.agent.asked, b.history.Entries())
	}
}

func TestAnOldOrMissingAgentIsSaid(t *testing.T) {
	for want, st := range map[string]AgentState{
		UnavailableDisconnected: {},
		UnavailableNotAllowed:   {Connected: true},
		UnavailableTooOld:       {Connected: true, Allowed: true},
	} {
		b := newBench(t)
		b.agent.st = st
		b.set(app("gitlab", "web"), watch.ReasonNotReady)
		b.wait(20)
		if p := b.problem("web"); p.Unavailable != want || len(b.agent.asked) != 0 {
			t.Errorf("%s: %+v, asked %v", want, p, b.agent.asked)
		}
		if n := b.count(events.SeverityWarning, want); n != 1 {
			t.Errorf("%s: %d alerts, want 1", want, n)
		}
	}
}

func TestAModuleOutOfSyncIsResynced(t *testing.T) {
	b := newBench(t)
	b.agent.st.Modules = []Module{{"gitlab", "OutOfSync"}, {"nexus", "Synced"}, {"traefik", "External"}}
	b.wait(12)
	if !slices.Equal(b.agent.asked, []string{"kind=resync;module=gitlab automatic"}) {
		t.Fatalf("asked %v", b.agent.asked)
	}
	b.agent.st.Modules[0].Sync = "Synced"
	b.wait(4)
	if e := b.history.Entries()[0]; e.Action != ActionResync || e.Result != "repaired" {
		t.Errorf("history = %+v", e)
	}
}

func TestAnInstallationIsNotAFailure(t *testing.T) {
	b := newBench(t)
	b.agent.st.Installing = true
	b.agent.st.Modules = []Module{{"gitlab", "OutOfSync"}}
	b.wait(20)
	if n := len(b.Status(context.Background()).Problems); n != 0 {
		t.Errorf("%d problems during an installation", n)
	}
}

func TestADiskAlmostFullIsOnlyAnAlert(t *testing.T) {
	b := newBench(t)
	b.agent.st.DisksFull = []string{"n1"}
	b.wait(12)
	if p := b.problem("n1"); p.Action != "" || p.Decision != DecisionAlertOnly {
		t.Errorf("problem = %+v", p)
	}
	if n := b.count(events.SeverityWarning, "manual work needed"); n != 1 {
		t.Errorf("%d alerts, want 1", n)
	}
	b.agent.st.DisksFull = nil
	b.wait(4)
	if n := len(b.Status(context.Background()).Problems); n != 0 {
		t.Errorf("%d problems after the end", n)
	}
}

func TestModes(t *testing.T) {
	b := newBench(t)
	b.SetMode(ModeDryRun)
	b.set(app("gitlab", "web"), watch.ReasonNotReady)
	b.wait(60)
	if len(b.agent.asked) != 0 || len(b.history.Entries()) != 1 {
		t.Fatalf("dry-run: asked %v, %d entries, want one", b.agent.asked, len(b.history.Entries()))
	}
	id := b.problem("web").ID
	b.SetMode(ModeOff)
	if err := b.Apply(context.Background(), id, "ada"); !errors.Is(err, ErrOff) {
		t.Errorf("off: apply = %v", err)
	}
	b.wait(5)
	if len(b.agent.asked) != 0 {
		t.Error("off: something was done")
	}
	b.SetMode(ModeActive)
	b.wait(1)
	if len(b.agent.asked) != 1 {
		t.Errorf("active: asked %v", b.agent.asked)
	}
	if b.SetMode("unknown"); b.Mode() != ModeDryRun {
		t.Error("an unknown mode must be careful")
	}
}

func TestAProposalExpiresWithTheFailure(t *testing.T) {
	b := newBench(t)
	key := app("gitlab", "web")
	b.set(key, watch.ReasonNotReady)
	b.wait(1)
	id := b.problem("web").ID
	b.set(key, "")
	b.wait(1)
	if err := b.Apply(context.Background(), id, "ada"); !errors.Is(err, ErrExpired) {
		t.Errorf("recovering: apply = %v", err)
	}
	b.wait(3)
	if err := b.Apply(context.Background(), id, "ada"); !errors.Is(err, ErrExpired) || len(b.agent.asked) != 0 {
		t.Errorf("over: apply = %v, asked %v", err, b.agent.asked)
	}
}

func TestADeletedWorkloadHasNoIncident(t *testing.T) {
	b := newBench(t)
	key := app("gitlab", "web")
	b.set(key, watch.ReasonNotReady)
	b.wait(11)
	b.store.Delete(key)
	b.wait(1)
	if n := len(b.Status(context.Background()).Problems); n != 0 || b.history.Entries()[0].Result != "deleted" {
		t.Errorf("%d problems, history %+v", n, b.history.Entries())
	}
}
