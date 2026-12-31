package audit

import (
	"errors"
	"strings"
	"testing"

	"github.com/SimBienvenueHoulBoumi/devzone-sentinel/internal/clusters"
)

// catalog is the one of the agents that do not send theirs yet.
var catalog = (*clusters.Base)(nil).CatalogOrLegacy()

func TestResolveModulesOrdersAndChecksDependencies(t *testing.T) {
	modules, total, needsDomain, err := resolveModules(catalog, []string{"zitadel", "cloudnative-pg", "traefik", "traefik"})
	if err != nil {
		t.Fatalf("resolveModules: %v", err)
	}
	if strings.Join(modules, ",") != "traefik,cloudnative-pg,zitadel" || !needsDomain {
		t.Errorf("modules = %v, needsDomain = %v", modules, needsDomain)
	}
	if want := ArgoCDMemoryBytes + (256+256+1536)<<20; total != want {
		t.Errorf("total = %d, want %d", total, want)
	}
	if _, _, _, err := resolveModules(catalog, []string{"zitadel", "traefik"}); !errors.Is(err, ErrMissingDependency) {
		t.Errorf("missing cloudnative-pg: err = %v", err)
	}
	if _, _, _, err := resolveModules(catalog, []string{"evil"}); !errors.Is(err, ErrUnknownModule) {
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
