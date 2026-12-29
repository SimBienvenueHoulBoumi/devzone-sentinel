package clusters

import (
	"strings"
	"testing"

	"github.com/SimBienvenueHoulBoumi/devzone-sentinel/internal/events"
)

func TestValidBase(t *testing.T) {
	ok := &Base{Allowed: true, Phase: "applying", Modules: []ModuleStatus{{Name: "traefik", Sync: "Synced", Health: "Healthy", URL: "https://traefik.example.org/"},
		{Name: "nexus", Sync: "Synced", Health: "Degraded", Message: "Job/devzone-nexus-nexus3-config-1: " + strings.Repeat("é", 160)}}}
	if !validBase(nil) || !validBase(ok) {
		t.Fatal("valid base refused")
	}
	many := make([]ModuleStatus, maxBaseModules+1)
	for i := range many {
		many[i].Name = "m"
	}
	for name, b := range map[string]*Base{
		"unknown phase":   {Phase: "hacked"},
		"error too long":  {Phase: "failed", Error: strings.Repeat("e", maxBaseError+1)},
		"too many":        {Modules: many},
		"unnamed module":  {Modules: []ModuleStatus{{Sync: "Synced"}}},
		"health too long": {Modules: []ModuleStatus{{Name: "m", Health: strings.Repeat("h", maxFieldLen+1)}}},
		"cause too long":  {Modules: []ModuleStatus{{Name: "m", Health: "Degraded", Message: strings.Repeat("c", maxModuleMessage+1)}}},
		"plain http url":  {Modules: []ModuleStatus{{Name: "m", URL: "http://m.example.org/"}}},
		"script url":      {Modules: []ModuleStatus{{Name: "m", URL: "javascript:alert(1)"}}},
		"url with user":   {Modules: []ModuleStatus{{Name: "m", URL: "https://u:p@m.example.org/"}}},
		"url too long":    {Modules: []ModuleStatus{{Name: "m", URL: "https://m.example.org/" + strings.Repeat("a", maxModuleURL)}}},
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
