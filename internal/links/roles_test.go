package links

import (
	"strings"
	"testing"
)

func TestRolesFrom(t *testing.T) {
	for name, c := range map[string]struct {
		ann  map[string]string
		want string
	}{
		"none":            {nil, ""},
		"annotation":      {map[string]string{annotationRoles: "nexus, nexus-read,"}, "nexus,nexus-read"},
		"middleware":      {map[string]string{annotationMiddlewares: "nexus-strip-identity@kubernetescrd,traefik-sso-nexus@kubernetescrd"}, "nexus"},
		"login only":      {map[string]string{annotationMiddlewares: "traefik-sso-login@kubernetescrd"}, ""},
		"other provider":  {map[string]string{annotationMiddlewares: "sso-nexus@file"}, ""},
		"annotation wins": {map[string]string{annotationRoles: "a", annotationMiddlewares: "sso-sso-b@kubernetescrd"}, "a"},
		"default SSO":     {map[string]string{annotationMiddlewares: "sso-sso-argocd-read@kubernetescrd"}, "argocd-read"},
	} {
		if got := strings.Join(rolesFrom(c.ann), ","); got != c.want {
			t.Errorf("%s: %q, want %q", name, got, c.want)
		}
	}
}
