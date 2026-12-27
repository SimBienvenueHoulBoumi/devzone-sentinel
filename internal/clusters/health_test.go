package clusters

import (
	"strings"
	"testing"
	"time"

	"github.com/SimBienvenueHoulBoumi/devzone-sentinel/internal/events"
)

func kinds(evs []events.Event) []events.Kind {
	out := []events.Kind{}
	for _, e := range evs {
		if e.Kind != events.KindCluster {
			out = append(out, e.Kind)
		}
	}
	return out
}

func TestHeartbeatPublishesEachHealthFactOnce(t *testing.T) {
	env := newTestEnv(t)
	_, _, _ = env.register(t, "lab-1")
	cl := mustAuthenticate(t, env)
	start := env.clock.now()

	h := &Health{
		Pressure: []NodePressure{{Node: "n1", Condition: "MemoryPressure"}},
		// Before the console started: not published again on the first heartbeat.
		OOMKills: []OOMKill{{Namespace: "gitlab", Pod: "web-1", Container: "webservice", At: start.Add(-time.Hour)}},
	}
	if err := env.reg.Heartbeat(cl, AgentInfo{Health: h}); err != nil {
		t.Fatal(err)
	}
	if got := kinds(env.bus.events); len(got) != 1 || got[0] != events.KindNodePressureStart {
		t.Fatalf("first heartbeat: %v", got)
	}

	// Same state: nothing new. Then a new OOM kill and an eviction, and the pressure ends.
	_ = env.reg.Heartbeat(cl, AgentInfo{Health: h})
	env.clock.advance(time.Minute)
	h2 := &Health{
		Pressure: []NodePressure{},
		OOMKills: append(h.OOMKills, OOMKill{Namespace: "gitlab", Pod: "web-1", Container: "webservice", At: env.clock.now()}),
		Evictions: []Eviction{{Namespace: "nexus", Pod: "nexus-0", At: env.clock.now(),
			Message: "The node was low on resource: memory."}},
	}
	if err := env.reg.Heartbeat(cl, AgentInfo{Health: h2}); err != nil {
		t.Fatal(err)
	}
	_ = env.reg.Heartbeat(cl, AgentInfo{Health: h2})
	got := kinds(env.bus.events)
	want := []events.Kind{events.KindNodePressureStart, events.KindNodePressureEnd, events.KindOOMKill, events.KindEviction}
	if strings.Join(toStrings(got), ",") != strings.Join(toStrings(want), ",") {
		t.Fatalf("events = %v, want %v", got, want)
	}
	for _, e := range env.bus.events {
		if e.Kind == events.KindOOMKill && (e.Severity != events.SeverityCritical || e.Subject != "lab-1/gitlab/web-1") {
			t.Errorf("oom event = %+v", e)
		}
	}
}

func toStrings(ks []events.Kind) []string {
	out := make([]string, 0, len(ks))
	for _, k := range ks {
		out = append(out, string(k))
	}
	return out
}

func TestHeartbeatRejectsInvalidHealth(t *testing.T) {
	many := make([]Eviction, maxHealthItems+1)
	for i := range many {
		many[i] = Eviction{Namespace: "n", Pod: "p"}
	}
	for name, h := range map[string]*Health{
		"unknown condition": {Pressure: []NodePressure{{Node: "n1", Condition: "Hacked"}}},
		"unnamed pod":       {OOMKills: []OOMKill{{Namespace: "n", Container: "c"}}},
		"too many":          {Evictions: many},
		"message too long":  {Evictions: []Eviction{{Namespace: "n", Pod: "p", Message: strings.Repeat("m", maxHealthMessage+1)}}},
	} {
		if err := ValidateAgentInfo(AgentInfo{Health: h}); err != ErrInvalid {
			t.Errorf("%s: err = %v, want ErrInvalid", name, err)
		}
	}
	if err := ValidateAgentInfo(AgentInfo{Health: &Health{}}); err != nil {
		t.Errorf("empty health refused: %v", err)
	}
}

func TestHealthKindsAreRefusedFromProbes(t *testing.T) {
	for _, k := range []events.Kind{events.KindNodePressureStart, events.KindNodePressureEnd, events.KindOOMKill, events.KindEviction} {
		if events.ValidKind(k) {
			t.Errorf("%s accepted from POST /api/events", k)
		}
	}
}
