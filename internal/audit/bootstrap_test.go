package audit

import (
	"errors"
	"strings"
	"testing"
)

func TestResolveModulesOrdersAndChecksDependencies(t *testing.T) {
	modules, total, needsDomain, err := resolveModules([]string{"zitadel", "cloudnative-pg", "traefik", "traefik"})
	if err != nil {
		t.Fatalf("resolveModules: %v", err)
	}
	if strings.Join(modules, ",") != "traefik,cloudnative-pg,zitadel" || !needsDomain {
		t.Errorf("modules = %v, needsDomain = %v", modules, needsDomain)
	}
	if want := ArgoCDMemoryBytes + (256+256+1536)*mi; total != want {
		t.Errorf("total = %d, want %d", total, want)
	}
	if _, _, _, err := resolveModules([]string{"zitadel", "traefik"}); !errors.Is(err, ErrMissingDependency) {
		t.Errorf("missing cloudnative-pg: err = %v", err)
	}
	if _, _, _, err := resolveModules([]string{"evil"}); !errors.Is(err, ErrUnknownModule) {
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
			got, err := bootstrapParams(tt.modules, tt.needsDomain, tt.domain, tt.issuer)
			if got != tt.want || !errors.Is(err, tt.err) {
				t.Errorf("bootstrapParams = %q, %v; want %q, %v", got, err, tt.want, tt.err)
			}
		})
	}
}

func TestCatalogExposesDependencies(t *testing.T) {
	for _, m := range Catalog() {
		if m.Requires == nil {
			t.Errorf("%s: requires is null", m.Name)
		}
		if m.Name == "gitlab" && (!m.NeedsDomain || len(m.Requires) != 2 || m.Requires[1] != "cloudnative-pg") {
			t.Errorf("gitlab module = %+v", m)
		}
		if m.Name == "sso" && (!m.NeedsDomain || !m.NeedsIssuer || strings.Join(m.Requires, ",") != "traefik,cert-manager,zitadel") {
			t.Errorf("sso module = %+v", m)
		}
		if m.Name == "devzone-org-operator" && (!m.NeedsDomain || len(m.Requires) != 1 || m.Requires[0] != "zitadel") {
			t.Errorf("operator module = %+v", m)
		}
		if (m.Name == "nexus" || m.Name == "monitoring") && (!m.NeedsDomain || len(m.Requires) != 1 || m.Requires[0] != "traefik") {
			t.Errorf("%s = %+v", m.Name, m)
		}
	}
}
