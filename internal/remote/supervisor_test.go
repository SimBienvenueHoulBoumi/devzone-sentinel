package remote

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/SimBienvenueHoulBoumi/devzone-sentinel/internal/clusters"
	"github.com/SimBienvenueHoulBoumi/devzone-sentinel/internal/events"
	"github.com/SimBienvenueHoulBoumi/devzone-sentinel/internal/metrics"
)

type fakeRegistry struct{ views []clusters.View }

func (f *fakeRegistry) List(context.Context) ([]clusters.View, error) { return f.views, nil }

type fakeAsker struct{ asked []string }

func (f *fakeAsker) RequestSupervision(_ context.Context, id string) error {
	f.asked = append(f.asked, id)
	return nil
}

func newTest(views ...clusters.View) (*Supervisor, *fakeRegistry, *fakeAsker, *time.Time) {
	now := time.Date(2027, 1, 2, 10, 0, 0, 0, time.UTC)
	reg, ask := &fakeRegistry{views: views}, &fakeAsker{}
	s := New(reg, ask, Options{NotReadyAfter: 5 * time.Minute, Retention: 24 * time.Hour, SaturationPercent: 90, SaturationSamples: 2},
		nil, func() time.Time { return now })
	return s, reg, ask, &now
}

func view(id, status string, supervision bool) clusters.View {
	return clusters.View{ID: id, Name: id, Status: status, Supervision: supervision}
}

func send(t *testing.T, s *Supervisor, id string, r Report) {
	t.Helper()
	raw, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Handle(id, raw); err != nil {
		t.Fatalf("report refused: %v", err)
	}
}

func TestAskOnlyRemoteConnectedClustersThatCanAnswer(t *testing.T) {
	own := view("own", clusters.StatusConnected, true)
	own.Current = true
	s, reg, ask, _ := newTest(own, view("a", clusters.StatusConnected, true), view("old", clusters.StatusConnected, false),
		view("off", clusters.StatusUnreachable, true))
	s.Ask(context.Background())
	if strings.Join(ask.asked, ",") != "a" {
		t.Fatalf("asked %v, want only a", ask.asked)
	}

	send(t, s, "a", Report{})
	reg.views = []clusters.View{own}
	s.Ask(context.Background())
	if len(s.clusters) != 0 {
		t.Fatal("a cluster removed from the registry is still kept")
	}
}

func TestGetTellsWhyAClusterCannotBeShown(t *testing.T) {
	own := view("own", clusters.StatusConnected, true)
	own.Current = true
	s, _, _, now := newTest(own, view("a", clusters.StatusConnected, true), view("old", clusters.StatusConnected, false))
	get := func(id string, want error, data bool) {
		t.Helper()
		c, err := s.Get(context.Background(), id)
		if !errors.Is(err, want) || (c != nil) != data {
			t.Fatalf("Get(%s) = %v, %v; want data %v and %v", id, c != nil, err, data, want)
		}
	}
	get("own", nil, false)
	get("nobody", ErrUnknown, false)
	get("old", ErrAgentTooOld, false)
	get("a", ErrNoData, false)
	send(t, s, "a", Report{})
	get("a", nil, true)
	*now = now.Add(FreshFor)
	get("a", ErrNoData, true)
}

func TestWorkloadsFollowTheRulesOfTheConsole(t *testing.T) {
	s, _, _, now := newTest(view("a", clusters.StatusConnected, true))
	shop := func(ready int32, reason string) Report {
		return Report{Workloads: []Workload{
			{Kind: "Deployment", Namespace: "shop", Name: "web", Desired: 2, Ready: ready, Reason: reason},
			{Kind: "StatefulSet", Namespace: "shop", Name: "db", Desired: 1, Ready: 1},
		}}
	}
	state := func() (bool, string) {
		for _, a := range s.clusters["a"].Apps.Snapshot() {
			if a.Key.Name == "web" {
				return a.Healthy, a.Reason
			}
		}
		t.Fatal("web is missing")
		return false, ""
	}
	send(t, s, "a", shop(1, ""))
	if ok, _ := state(); !ok {
		t.Fatal("a missing pod fails at once: a rollout would raise an alert")
	}
	*now = now.Add(5 * time.Minute)
	send(t, s, "a", shop(1, ""))
	if ok, reason := state(); ok || reason != "NotReady" {
		t.Fatalf("after the delay: healthy=%v reason=%q", ok, reason)
	}
	send(t, s, "a", shop(2, ""))
	send(t, s, "a", shop(1, "CrashLoopBackOff"))
	if ok, _ := state(); ok {
		t.Fatal("a crash loop must fail at once")
	}
	// The workload is deleted while it fails: its alert ends.
	send(t, s, "a", Report{})
	if n := len(s.clusters["a"].Apps.Snapshot()); n != 0 {
		t.Fatalf("%d workloads left", n)
	}
	var kinds []string
	for _, e := range s.clusters["a"].Events.Snapshot() {
		kinds = append(kinds, string(e.Kind))
	}
	if got := strings.Join(kinds, " "); got != "app_unhealthy app_recovered app_unhealthy app_recovered" {
		t.Fatalf("events: %s", got)
	}
}

func TestMeasuresAndSaturation(t *testing.T) {
	s, _, _, now := newTest(view("a", clusters.StatusConnected, true))
	r := Report{
		Nodes: []Node{{Name: "n1", CPU: 1000, CPUAllocatable: 4000, Memory: 95, MemoryAllocatable: 100}, {Name: "unknown", CPU: 5}},
		Apps: []App{{Namespace: "shop", Name: "web", CPU: 100, Memory: 300, MemoryRequest: 200, Measured: true},
			{Namespace: "shop", Name: "db", CPU: 50, Memory: 100, MemoryRequest: 50, Measured: true},
			{Namespace: "jobs", Name: "nightly", MemoryRequest: 10}},
	}
	send(t, s, "a", r)
	*now = now.Add(Interval)
	send(t, s, "a", r)
	c := s.clusters["a"]
	last := func(metric, scope, name string) float64 {
		series := c.Metrics.Query(metrics.Query{Metric: metric, Scope: scope, Unit: metrics.UnitFor(metric, scope), Name: name,
			From: now.Add(-time.Hour), To: *now, Step: metrics.DefaultStep})
		if len(series) != 1 || len(series[0].Points) != 2 {
			return -1
		}
		return series[0].Points[1].Value
	}
	for _, tc := range []struct {
		metric, scope, name string
		want                float64
	}{
		{"cpu", "node", "n1", 25}, {"memory", "node", "n1", 95}, {"cpu", "node", "unknown", -1},
		{"memory", "namespace", "shop", 400}, {"memory_request", "namespace", "shop", 250}, {"cpu", "app", "shop/web", 100},
		// Without a measure, the use is unknown, not zero.
		{"memory", "app", "jobs/nightly", -1}, {"memory", "namespace", "jobs", -1}, {"memory_request", "app", "jobs/nightly", 10},
	} {
		if got := last(tc.metric, tc.scope, tc.name); got != tc.want {
			t.Errorf("%s %s %s = %v, want %v", tc.metric, tc.scope, tc.name, got, tc.want)
		}
	}
	evs := c.Events.Snapshot()
	if len(evs) != 1 || evs[0].Kind != events.KindSaturationStart || evs[0].Subject != "n1" {
		t.Fatalf("events: %+v", evs)
	}
}

func TestReportsOutOfContractAreRefused(t *testing.T) {
	s, _, _, _ := newTest(view("a", clusters.StatusConnected, true))
	many := `{"apps":[` + strings.TrimSuffix(strings.Repeat(`{"namespace":"n","name":"a"},`, maxApps+1), ",") + `]}`
	for name, raw := range map[string]string{
		"not an object":  `[]`,
		"unknown kind":   `{"workloads":[{"kind":"Secret","namespace":"n","name":"a"}]}`,
		"unknown reason": `{"workloads":[{"kind":"Deployment","namespace":"n","name":"a","reason":"<b>"}]}`,
		"negative":       `{"workloads":[{"kind":"Deployment","namespace":"n","name":"a","ready":-1}]}`,
		"no name":        `{"nodes":[{"cpu":1}]}`,
		"long name":      `{"nodes":[{"name":"` + strings.Repeat("a", maxName+1) + `"}]}`,
		"negative usage": `{"apps":[{"namespace":"n","name":"a","memory":-1}]}`,
		"too many":       many,
	} {
		if err := s.Handle("a", json.RawMessage(raw)); !errors.Is(err, ErrInvalidReport) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if len(s.clusters) != 0 {
		t.Fatal("a refused report left a state")
	}
}
