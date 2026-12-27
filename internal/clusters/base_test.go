package clusters

import (
	"strings"
	"testing"
)

func TestValidBase(t *testing.T) {
	ok := &Base{Allowed: true, Phase: "applying", Modules: []ModuleStatus{{Name: "traefik", Sync: "Synced", Health: "Healthy"},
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
