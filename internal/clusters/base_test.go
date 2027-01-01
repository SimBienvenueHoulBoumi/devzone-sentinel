package clusters

import (
	"strings"
	"testing"

	"github.com/SimBienvenueHoulBoumi/devzone-sentinel/internal/events"
)

func TestValidBase(t *testing.T) {
	ok := &Base{Allowed: true, Phase: "applying", Modules: []ModuleStatus{{Name: "traefik", Sync: "Synced", Health: "Healthy", URL: "https://traefik.example.org/"},
		{Name: "nexus", Sync: "Synced", Health: "Degraded", Message: "Job/devzone-nexus-nexus3-config-1: " + strings.Repeat("é", 160)}}}
	ok.Modules = append(ok.Modules, ModuleStatus{Name: "gitlab", Version: "19.6.3", Available: "19.6.4", Security: true, Previous: "19.6.2",
		Update: &ModuleUpdate{Step: "copying", From: "19.6.3", To: "19.6.4"}})
	if !validBase(nil) || !validBase(ok) {
		t.Fatal("valid base refused")
	}
	many := make([]ModuleStatus, maxBaseModules+1)
	for i := range many {
		many[i].Name = "m"
	}
	for name, b := range map[string]*Base{
		"unknown phase":    {Phase: "hacked"},
		"error too long":   {Phase: "failed", Error: strings.Repeat("e", maxBaseError+1)},
		"too many":         {Modules: many},
		"unnamed module":   {Modules: []ModuleStatus{{Sync: "Synced"}}},
		"health too long":  {Modules: []ModuleStatus{{Name: "m", Health: strings.Repeat("h", maxFieldLen+1)}}},
		"cause too long":   {Modules: []ModuleStatus{{Name: "m", Health: "Degraded", Message: strings.Repeat("c", maxModuleMessage+1)}}},
		"plain http url":   {Modules: []ModuleStatus{{Name: "m", URL: "http://m.example.org/"}}},
		"script url":       {Modules: []ModuleStatus{{Name: "m", URL: "javascript:alert(1)"}}},
		"url with user":    {Modules: []ModuleStatus{{Name: "m", URL: "https://u:p@m.example.org/"}}},
		"url too long":     {Modules: []ModuleStatus{{Name: "m", URL: "https://m.example.org/" + strings.Repeat("a", maxModuleURL)}}},
		"unknown step":     {Modules: []ModuleStatus{{Name: "m", Update: &ModuleUpdate{Step: "hacked"}}}},
		"version too long": {Modules: []ModuleStatus{{Name: "m", Available: strings.Repeat("1", maxFieldLen+1)}}},
		"reason too long":  {Modules: []ModuleStatus{{Name: "m", Update: &ModuleUpdate{Step: StepFailed, Error: strings.Repeat("e", maxModuleMessage+1)}}}},
	} {
		if validBase(b) {
			t.Errorf("%s accepted", name)
		}
	}
}

func TestHeartbeatRejectsInvalidBase(t *testing.T) {
	if err := ValidateAgentInfo(AgentInfo{Base: &Base{Phase: "hacked"}}); err != ErrInvalid {
		t.Errorf("err = %v, want ErrInvalid", err)
	}
}

func TestServiceEventsOpenAndCloseOnce(t *testing.T) {
	st := map[string]bool{}
	bad := &Base{Modules: []ModuleStatus{{Name: "gitlab", Attention: true, Message: "secret lost"}, {Name: "nexus"}}}
	got := serviceEvents("local", st, bad)
	if len(got) != 1 || got[0].Kind != events.KindAppUnhealthy || got[0].Subject != "local/gitlab" || !strings.Contains(got[0].Message, "secret lost") {
		t.Fatalf("events = %+v", got)
	}
	if got := serviceEvents("local", st, bad); len(got) != 0 {
		t.Errorf("same alert published twice: %+v", got)
	}
	// A heartbeat without the base says nothing: the alert stays.
	if got := serviceEvents("local", st, nil); len(got) != 0 {
		t.Errorf("without base: %+v", got)
	}
	// Fixed, or removed from the cluster: closed once.
	got = serviceEvents("local", st, &Base{})
	if len(got) != 1 || got[0].Kind != events.KindAppRecovered || got[0].Subject != "local/gitlab" {
		t.Errorf("events = %+v", got)
	}
	if got := serviceEvents("local", st, &Base{}); len(got) != 0 {
		t.Errorf("closed twice: %+v", got)
	}
}

func TestUpdateEventsTellTheEndOnce(t *testing.T) {
	st := map[string]ModuleUpdate{}
	at := func(u *ModuleUpdate) *Base { return &Base{Modules: []ModuleStatus{{Name: "gitlab", Update: u}}} }
	moving := &ModuleUpdate{Step: "copying", To: "19.6.4"}
	failed := &ModuleUpdate{Step: StepFailed, To: "19.6.4", Error: "no space"}
	for i, step := range []struct {
		base *Base
		want string
	}{
		{at(failed), ""}, // seen after a restart of the console: already old.
		{at(moving), ""}, {nil, ""}, {at(failed), "failed: no space"}, {at(failed), ""},
		{at(moving), ""}, {at(nil), "now runs version 19.6.4"}, {at(nil), ""},
	} {
		got := updateEvents("local", st, step.base)
		if (step.want == "") != (len(got) == 0) || len(got) == 1 && !strings.Contains(got[0].Message, step.want) {
			t.Errorf("step %d: events = %+v, want %q", i, got, step.want)
		}
	}
}

func TestStandbyEventsTellTheAutomaticSleepOnce(t *testing.T) {
	st := map[string]bool{}
	after := func(seconds int64, asleep bool) *Base {
		return &Base{Modules: []ModuleStatus{{Name: "gitlab", Asleep: asleep, IdleAfter: &seconds}}}
	}
	for i, step := range []struct {
		base *Base
		want string
	}{
		{after(7200, true), ""}, // seen after a restart of the console: already old.
		{after(7200, true), ""}, {nil, ""}, {after(7200, false), "awake again"}, {after(7200, false), ""}, {after(7200, true), "asleep"},
		// Without the automatic sleep, somebody asked for it: the request is already in the activity.
		{after(0, false), ""}, {after(0, true), ""},
	} {
		got := standbyEvents("local", st, step.base)
		if (step.want == "") != (len(got) == 0) || len(got) == 1 && !strings.Contains(got[0].Message, step.want) {
			t.Errorf("step %d: events = %+v, want %q", i, got, step.want)
		}
	}
}

func TestTheMemoryOfTheClusterIsBounded(t *testing.T) {
	for _, m := range []Memory{{Limit: 0}, {Limit: 100}, {Limit: 70, Used: -1}, {Limit: 70, Total: -1}} {
		if validBase(&Base{Memory: &m}) {
			t.Errorf("%+v accepted", m)
		}
	}
	if !validBase(&Base{Memory: &Memory{Automatic: true, Limit: 70}}) {
		t.Error("a memory not measured yet is refused")
	}
}

func TestTheMeasuresOfAServiceAreBounded(t *testing.T) {
	short := int64(60)
	for name, m := range map[string]ModuleStatus{"negative memory": {Name: "gitlab", Memory: -1}, "delay": {Name: "gitlab", IdleAfter: &short}} {
		if validBase(&Base{Modules: []ModuleStatus{m}}) {
			t.Errorf("%s accepted", name)
		}
	}
}
