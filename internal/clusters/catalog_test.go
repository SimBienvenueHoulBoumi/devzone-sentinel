package clusters

import (
	"slices"
	"testing"
)

func TestLegacyCatalogServesOlderAgents(t *testing.T) {
	if c := (&Base{}).CatalogOrLegacy(); len(c) == 0 || !slices.ContainsFunc(c, func(m Module) bool { return m.Name == "gitlab" && m.Offered }) {
		t.Errorf("legacy catalog = %+v", c)
	}
	own := []Module{{Name: "x"}}
	if c := (&Base{Catalog: own}).CatalogOrLegacy(); len(c) != 1 || c[0].Name != "x" {
		t.Errorf("the catalog of the agent must win: %+v", c)
	}
}

// Names end up in signed parameters and secrets in a command the user copies: nothing else than plain names.
func TestValidCatalogRefusesWhatCouldBeInjected(t *testing.T) {
	good := func() Module {
		return Module{Name: "gitlab", Namespace: "gitlab", Title: Text{"G", "G"}, About: Text{"a", "a"}, Secret: "gitlab/gitlab-root",
			Entry: "http://gitlab.gitlab.svc", Roles: []ModuleRole{{"gitlab-user", "use"}}}
	}
	if !validCatalog([]Module{good()}) {
		t.Fatal("a plain module was refused")
	}
	for name, change := range map[string]func(*Module){
		"module name":  func(m *Module) { m.Name = "gitlab;domain=evil" },
		"namespace":    func(m *Module) { m.Namespace = "a b" },
		"secret":       func(m *Module) { m.Secret = "gitlab/x; rm -rf ~" },
		"entry":        func(m *Module) { m.Entry = "javascript:alert(1)" },
		"level":        func(m *Module) { m.Roles[0].Level = "root" },
		"no title":     func(m *Module) { m.Title.EN = "" },
		"dependency":   func(m *Module) { m.Requires = []string{"absent"} },
		"credentials":  func(m *Module) { m.Entry = "http://a:b@host" },
		"newline name": func(m *Module) { m.Name = "gitlab\n" },
	} {
		m := good()
		change(&m)
		if validCatalog([]Module{m}) {
			t.Errorf("%s: accepted", name)
		}
	}
	if validCatalog([]Module{good(), good()}) {
		t.Error("duplicate accepted")
	}
}

func TestPartOf(t *testing.T) {
	for ns, want := range map[string]Part{
		"gitlab": PartService, "traefik": PartPlatform, "argocd": PartPlatform, "kube-system": PartPlatform,
		"devzone-sentinel": PartPlatform, "devzone-apps": PartApplication, "shop": PartApplication, "default": PartApplication,
	} {
		if got := PartOf(ns, legacyCatalog, []string{"devzone-apps"}); got != want {
			t.Errorf("%s = %s, want %s", ns, got, want)
		}
	}
}
