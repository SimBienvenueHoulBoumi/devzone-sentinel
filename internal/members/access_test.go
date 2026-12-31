package members

import (
	"testing"

	"github.com/SimBienvenueHoulBoumi/devzone-sentinel/internal/clusters"
)

func TestDescribeSaysWhichServiceIsInstalled(t *testing.T) {
	catalog := (*clusters.Base)(nil).CatalogOrLegacy()
	describe := func(installed map[string]bool) map[string]Role {
		roles := []Role{{Key: "portal"}, {Key: "gitlab-user"}, {Key: "grafana-user"}, {Key: "traefik-admin"}, {Key: "custom"}}
		Describe(roles, catalog, installed)
		out := map[string]Role{}
		for _, r := range roles {
			out[r.Key] = r
		}
		return out
	}
	got := describe(map[string]bool{"gitlab": true})
	if r := got["gitlab-user"]; r.Service != "gitlab" || r.Level != LevelUse || r.Installed == nil || !*r.Installed || r.ServiceTitle.FR != "GitLab" {
		t.Errorf("gitlab = %+v", r)
	}
	if r := got["grafana-user"]; r.Service != "monitoring" || r.Installed == nil || *r.Installed {
		t.Errorf("grafana = %+v", r)
	}
	// Core and platform parts are never said missing.
	for _, key := range []string{"portal", "traefik-admin"} {
		if r := got[key]; r.Service == "" || r.Installed != nil {
			t.Errorf("%s = %+v", key, r)
		}
	}
	if r := got["custom"]; r.Service != "" || r.ServiceTitle != nil {
		t.Errorf("custom = %+v", r)
	}
	if r := describe(nil)["grafana-user"]; r.Installed != nil {
		t.Errorf("no agent has answered, yet installed = %v", *r.Installed)
	}
}
