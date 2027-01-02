package audit

import (
	"errors"
	"strings"
	"testing"

	"github.com/SimBienvenueHoulBoumi/devzone-sentinel/internal/clusters"
)

// catalog is the one of the agents that do not send theirs yet.
var catalog = (*clusters.Base)(nil).CatalogOrLegacy()

// alone: no service shares its memory.
func alone(clusters.Module) bool { return false }

// GitLab and Nexus sleep in turn: a third service is not refused because of their sum.
func TestServicesThatSleepCountOnceForTheLargest(t *testing.T) {
	hour, never := int64(3600), int64(0)
	module := func(name string, gi int64, canSleep bool) clusters.Module {
		return clusters.Module{Name: name, MemoryBytes: gi << 30, CanSleep: canSleep}
	}
	services := []clusters.Module{module("nexus", 3, true), module("monitoring", 2, false), module("gitlab", 4, true)}
	on := &clusters.Memory{Automatic: true}
	for name, tc := range map[string]struct {
		base *clusters.Base
		want int64
	}{
		"both have a delay":           {&clusters.Base{Modules: []clusters.ModuleStatus{{Name: "gitlab", CanSleep: true, IdleAfter: &hour}, {Name: "nexus", CanSleep: true, IdleAfter: &hour}}}, 2 + 4},
		"one set to never sleep":      {&clusters.Base{Memory: on, Modules: []clusters.ModuleStatus{{Name: "gitlab", CanSleep: true, IdleAfter: &never}, {Name: "nexus", CanSleep: true, IdleAfter: &hour}}}, 2 + 4 + 3},
		"never, but asleep":           {&clusters.Base{Modules: []clusters.ModuleStatus{{Name: "gitlab", CanSleep: true, IdleAfter: &never}, {Name: "nexus", CanSleep: true, Asleep: true, IdleAfter: &never}}}, 2 + 4 + 3},
		"new, automatic management":   {&clusters.Base{Memory: on}, 2 + 4},
		"new, no automatic":           {&clusters.Base{Memory: &clusters.Memory{}}, 2 + 4 + 3},
		"agent without this delay":    {&clusters.Base{Modules: []clusters.ModuleStatus{{Name: "gitlab", CanSleep: true}, {Name: "nexus", CanSleep: true}}}, 2 + 4 + 3},
		"cluster without information": {nil, 2 + 4 + 3},
	} {
		_, total, _, err := resolveModules(services, []string{"gitlab", "nexus", "monitoring"}, tc.base.SharesMemory)
		if err != nil || total != ArgoCDMemoryBytes+tc.want<<30 {
			t.Errorf("%s: %d GiB, want %d (%v)", name, (total-ArgoCDMemoryBytes)>>30, tc.want, err)
		}
	}
}

func TestResolveModulesOrdersAndChecksDependencies(t *testing.T) {
	modules, total, needsDomain, err := resolveModules(catalog, []string{"zitadel", "cloudnative-pg", "traefik", "traefik"}, alone)
	if err != nil {
		t.Fatalf("resolveModules: %v", err)
	}
	if strings.Join(modules, ",") != "traefik,cloudnative-pg,zitadel" || !needsDomain {
		t.Errorf("modules = %v, needsDomain = %v", modules, needsDomain)
	}
	if want := ArgoCDMemoryBytes + (256+256+1536)<<20; total != want {
		t.Errorf("total = %d, want %d", total, want)
	}
	if _, _, _, err := resolveModules(catalog, []string{"zitadel", "traefik"}, alone); !errors.Is(err, ErrMissingDependency) {
		t.Errorf("missing cloudnative-pg: err = %v", err)
	}
	if _, _, _, err := resolveModules(catalog, []string{"evil"}, alone); !errors.Is(err, ErrUnknownModule) {
		t.Errorf("unknown module: err = %v", err)
	}
}

func TestBootstrapParams(t *testing.T) {
	tests := []struct {
		name        string
		modules     []string
		needsDomain bool
		domain      string
		issuer      string
		want        string
		err         error
	}{
		{"modules only", []string{"traefik"}, false, "", "", "modules=traefik", nil},
		{"domain and issuer", []string{"traefik", "cert-manager"}, false, "devzone.example.org", "selfsigned", "modules=traefik,cert-manager;domain=devzone.example.org;issuer=selfsigned", nil},
		{"domain required", []string{"traefik", "nexus"}, true, "", "", "", ErrInvalidDomain},
		{"single label", []string{"traefik"}, false, "localhost", "", "", ErrInvalidDomain},
		{"uppercase", []string{"traefik"}, false, "Example.org", "", "", ErrInvalidDomain},
		{"injection", []string{"traefik"}, false, "example.org;issuer=x", "", "", ErrInvalidDomain},
		{"unknown issuer", []string{"traefik", "cert-manager"}, false, "", "letsencrypt", "", ErrInvalidDomain},
		{"issuer without cert-manager", []string{"traefik"}, false, "", "selfsigned", "", ErrMissingDependency},
		{"sso without issuer", []string{"traefik", "cert-manager", "cloudnative-pg", "zitadel", "sso"}, true, "devzone.example.org", "", "", ErrInvalidDomain},
		{"sso with issuer", []string{"traefik", "cert-manager", "cloudnative-pg", "zitadel", "sso"}, true, "devzone.example.org", "selfsigned",
			"modules=traefik,cert-manager,cloudnative-pg,zitadel,sso;domain=devzone.example.org;issuer=selfsigned", nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := bootstrapParams(catalog, tt.modules, tt.needsDomain, tt.domain, tt.issuer)
			if got != tt.want || !errors.Is(err, tt.err) {
				t.Errorf("bootstrapParams = %q, %v; want %q, %v", got, err, tt.want, tt.err)
			}
		})
	}
}
