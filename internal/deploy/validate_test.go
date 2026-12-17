package deploy

import (
	"strings"
	"testing"
)

// testOptions reprend la configuration par défaut de sentinel.
func testOptions() Options {
	return Options{
		Registry:   "harbor.devzone.internal/",
		Namespaces: []string{"devzone-apps", "org-acme"},
		Roles:      []string{"portail"},
	}
}

// validRequest est une demande qui passe toutes les règles ; chaque cas en modifie un champ.
func validRequest() Request {
	return Request{
		Namespace: "devzone-apps",
		Name:      "shop-api",
		Image:     "harbor.devzone.internal/shop/api:1.2.3",
		Port:      8080,
		Replicas:  2,
		Role:      "portail",
		Resources: Resources{CPU: "500m", Memory: "512Mi"},
	}
}

func TestValidate(t *testing.T) {
	tests := []struct {
		name       string
		mutate     func(r *Request)
		wantFields []string
	}{
		{name: "demande valide", mutate: func(r *Request) {}, wantFields: nil},
		{name: "nom avec majuscule", mutate: func(r *Request) { r.Name = "Shop" }, wantFields: []string{"name"}},
		{name: "nom commençant par un tiret", mutate: func(r *Request) { r.Name = "-shop" }, wantFields: []string{"name"}},
		{name: "nom de 41 caractères", mutate: func(r *Request) { r.Name = strings.Repeat("a", 41) }, wantFields: []string{"name"}},
		{name: "nom de 40 caractères accepté", mutate: func(r *Request) { r.Name = strings.Repeat("a", 40) }, wantFields: nil},
		{name: "namespace non autorisé", mutate: func(r *Request) { r.Namespace = "kube-system" }, wantFields: []string{"namespace"}},
		{name: "namespace d'organisation autorisé", mutate: func(r *Request) { r.Namespace = "org-acme" }, wantFields: nil},
		{name: "image hors registre", mutate: func(r *Request) { r.Image = "docker.io/shop/api:1.0" }, wantFields: []string{"image"}},
		{name: "préfixe de registre sans slash", mutate: func(r *Request) { r.Image = "harbor.devzone.internal.evil/x:1" }, wantFields: []string{"image"}},
		{name: "image sans tag", mutate: func(r *Request) { r.Image = "harbor.devzone.internal/shop/api" }, wantFields: []string{"image"}},
		{name: "tag latest refusé", mutate: func(r *Request) { r.Image = "harbor.devzone.internal/shop/api:latest" }, wantFields: []string{"image"}},
		{name: "image avec espace", mutate: func(r *Request) { r.Image = "harbor.devzone.internal/shop/api:1 2" }, wantFields: []string{"image"}},
		{name: "port zéro", mutate: func(r *Request) { r.Port = 0 }, wantFields: []string{"port"}},
		{name: "port 65535 accepté", mutate: func(r *Request) { r.Port = 65535 }, wantFields: nil},
		{name: "port 65536", mutate: func(r *Request) { r.Port = 65536 }, wantFields: []string{"port"}},
		{name: "rôle inconnu", mutate: func(r *Request) { r.Role = "admin" }, wantFields: []string{"role"}},
		{name: "replicas zéro", mutate: func(r *Request) { r.Replicas = 0 }, wantFields: []string{"replicas"}},
		{name: "replicas 5 accepté", mutate: func(r *Request) { r.Replicas = 5 }, wantFields: nil},
		{name: "replicas 6", mutate: func(r *Request) { r.Replicas = 6 }, wantFields: []string{"replicas"}},
		{name: "cpu au-dessus de 2", mutate: func(r *Request) { r.Resources.CPU = "2500m" }, wantFields: []string{"resources.cpu"}},
		{name: "cpu égale à 2 acceptée", mutate: func(r *Request) { r.Resources.CPU = "2" }, wantFields: nil},
		{name: "cpu nulle", mutate: func(r *Request) { r.Resources.CPU = "0" }, wantFields: []string{"resources.cpu"}},
		{name: "cpu non parsable", mutate: func(r *Request) { r.Resources.CPU = "beaucoup" }, wantFields: []string{"resources.cpu"}},
		{name: "memory au-dessus de 2Gi", mutate: func(r *Request) { r.Resources.Memory = "3Gi" }, wantFields: []string{"resources.memory"}},
		{name: "memory égale à 2Gi acceptée", mutate: func(r *Request) { r.Resources.Memory = "2Gi" }, wantFields: nil},
		{name: "plusieurs champs fautifs", mutate: func(r *Request) {
			r.Name = "BAD"
			r.Replicas = 9
			r.Image = "harbor.devzone.internal/x:latest"
		}, wantFields: []string{"name", "image", "replicas"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := validRequest()
			tt.mutate(&req)
			errs := Validate(req, testOptions())
			got := make([]string, 0, len(errs))
			for _, e := range errs {
				got = append(got, e.Field)
				if e.Message == "" {
					t.Errorf("message vide pour le champ %q", e.Field)
				}
			}
			if !sameFields(got, tt.wantFields) {
				t.Errorf("champs fautifs = %v, attendus %v", got, tt.wantFields)
			}
		})
	}
}

// sameFields compare deux listes de champs dans l'ordre.
func sameFields(got, want []string) bool {
	if len(got) != len(want) {
		return false
	}
	for i := range got {
		if got[i] != want[i] {
			return false
		}
	}
	return true
}
