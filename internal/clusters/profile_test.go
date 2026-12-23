package clusters

import (
	"errors"
	"strings"
	"testing"
)

func sampleProfile() *Profile {
	return &Profile{
		Distribution:   "minikube",
		Architectures:  []string{"arm64"},
		Allocatable:    Resources{CPUMillicores: 4000, MemoryBytes: 8 << 30},
		StorageClasses: []StorageClass{{Name: "standard", Provisioner: "k8s.io/minikube-hostpath", Default: true}},
		IngressClasses: []IngressClass{},
		Tools:          Tools{ArgoCD: true},
	}
}

func TestHeartbeatExposesTheProfileAndKeepsIt(t *testing.T) {
	env := newTestEnv(t)
	_, _, _ = env.register(t, "lab-1")
	cl := mustAuthenticate(t, env)

	if v := mustList(t, env)[0]; v.Profile != nil {
		t.Fatalf("profile before any heartbeat: %+v", v.Profile)
	}
	if err := env.reg.Heartbeat(cl, AgentInfo{KubeVersion: "v1.34.1", Profile: sampleProfile()}); err != nil {
		t.Fatalf("heartbeat: %v", err)
	}
	if p := mustList(t, env)[0].Profile; p == nil || p.Distribution != "minikube" || p.Allocatable.MemoryBytes != 8<<30 {
		t.Fatalf("profile after heartbeat: %+v", p)
	}
	// A heartbeat without a profile keeps the last one known.
	if err := env.reg.Heartbeat(cl, AgentInfo{KubeVersion: "v1.34.1"}); err != nil {
		t.Fatalf("heartbeat: %v", err)
	}
	if p := mustList(t, env)[0].Profile; p == nil || !p.Tools.ArgoCD {
		t.Fatalf("profile lost by a heartbeat without one: %+v", p)
	}
}

func TestProfileOutOfBoundsIsRefused(t *testing.T) {
	tooMany := sampleProfile()
	tooMany.StorageClasses = make([]StorageClass, maxProfileItems+1)
	longName := sampleProfile()
	longName.IngressClasses = []IngressClass{{Name: strings.Repeat("a", maxProfileName+1)}}
	negative := sampleProfile()
	negative.Allocatable.MemoryBytes = -1
	for name, p := range map[string]*Profile{"too many items": tooMany, "long name": longName, "negative memory": negative} {
		if err := ValidateAgentInfo(AgentInfo{Profile: p}); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: err = %v, want ErrInvalid", name, err)
		}
	}
	if err := ValidateAgentInfo(AgentInfo{Profile: sampleProfile()}); err != nil {
		t.Errorf("valid profile refused: %v", err)
	}
}
