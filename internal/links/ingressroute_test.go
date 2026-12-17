package links

import (
	"reflect"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/client-go/discovery"
	fakediscovery "k8s.io/client-go/discovery/fake"
	"k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/tools/cache"
)

// newIngressRoute construit une IngressRoute non typée avec les annotations et la règle match donnés.
func newIngressRoute(ns, name string, ann map[string]string, match string) *unstructured.Unstructured {
	annotations := make(map[string]any, len(ann))
	for k, v := range ann {
		annotations[k] = v
	}
	obj := map[string]any{
		"apiVersion": "traefik.io/v1alpha1",
		"kind":       "IngressRoute",
		"metadata": map[string]any{
			"namespace":   ns,
			"name":        name,
			"annotations": annotations,
		},
		"spec": map[string]any{
			"routes": []any{map[string]any{"kind": "Rule", "match": match}},
		},
	}
	return &unstructured.Unstructured{Object: obj}
}

// newIngressRouteLister alimente un indexeur avec les IngressRoute données et retourne son lister générique.
func newIngressRouteLister(t *testing.T, objs ...*unstructured.Unstructured) cache.GenericLister {
	t.Helper()
	idx := cache.NewIndexer(cache.MetaNamespaceKeyFunc, cache.Indexers{})
	for _, o := range objs {
		if err := idx.Add(o); err != nil {
			t.Fatalf("ajout de %s: %v", o.GetName(), err)
		}
	}
	return cache.NewGenericLister(idx, IngressRouteGVR.GroupResource())
}

func TestHostFromMatch(t *testing.T) {
	tests := []struct {
		name  string
		match string
		want  string
	}{
		{name: "Host seul", match: "Host(`app.example.com`)", want: "app.example.com"},
		{name: "avec &&", match: "Host(`app.example.com`) && PathPrefix(`/x`)", want: "app.example.com"},
		{name: "plusieurs hôtes, le premier", match: "Host(`a.example.com`, `b.example.com`)", want: "a.example.com"},
		{name: "plusieurs règles Host, la première", match: "Host(`a.example.com`) || Host(`b.example.com`)", want: "a.example.com"},
		{name: "absent", match: "PathPrefix(`/x`)", want: ""},
		{name: "HostRegexp non retenu", match: "HostRegexp(`{sub:.+}.example.com`)", want: ""},
		{name: "vide", match: "", want: ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := hostFromMatch(tt.match); got != tt.want {
				t.Fatalf("hostFromMatch(%q)=%q want %q", tt.match, got, tt.want)
			}
		})
	}
}

func TestIngressRouteLinkSource(t *testing.T) {
	enabled := map[string]string{
		"gethomepage.dev/enabled": "true",
		"gethomepage.dev/name":    "Traefik",
		"gethomepage.dev/group":   "Réseau",
	}
	tests := []struct {
		name  string
		items []*unstructured.Unstructured
		want  []Link
	}{
		{
			name:  "hôte extrait du match",
			items: []*unstructured.Unstructured{newIngressRoute("traefik", "dash", enabled, "Host(`t.example.com`) && PathPrefix(`/`)")},
			want:  []Link{{Namespace: "traefik", Name: "Traefik", Group: "Réseau", URL: "https://t.example.com/"}},
		},
		{
			name: "href https prioritaire",
			items: []*unstructured.Unstructured{newIngressRoute("traefik", "dash", map[string]string{
				"gethomepage.dev/enabled": "true",
				"gethomepage.dev/name":    "Dash",
				"gethomepage.dev/href":    "https://dash.example.com/ui",
			}, "Host(`t.example.com`)")},
			want: []Link{{Namespace: "traefik", Name: "Dash", URL: "https://dash.example.com/ui"}},
		},
		{
			name:  "enabled absent ignorée",
			items: []*unstructured.Unstructured{newIngressRoute("traefik", "dash", map[string]string{"gethomepage.dev/name": "X"}, "Host(`t.example.com`)")},
			want:  []Link{},
		},
		{
			name:  "sans host ni href ignorée",
			items: []*unstructured.Unstructured{newIngressRoute("traefik", "dash", enabled, "PathPrefix(`/`)")},
			want:  []Link{},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := NewIngressRouteLinkSource(newIngressRouteLister(t, tt.items...)).Links()
			if !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("got %+v want %+v", got, tt.want)
			}
		})
	}
}

func TestIngressRouteLinkSourceNilLister(t *testing.T) {
	if got := NewIngressRouteLinkSource(nil).Links(); len(got) != 0 {
		t.Fatalf("liste attendue vide, reçu %+v", got)
	}
}

func TestMergedLinkSource(t *testing.T) {
	ingress := newLister(t, newIngress("app", map[string]string{
		"gethomepage.dev/enabled": "true",
		"gethomepage.dev/name":    "App",
		"gethomepage.dev/group":   "Tools",
	}, "a.example.com"))
	routes := newIngressRouteLister(t,
		// Même URL que l'Ingress : doit être dédoublonnée.
		newIngressRoute("ns2", "app-route", map[string]string{
			"gethomepage.dev/enabled": "true",
			"gethomepage.dev/name":    "App bis",
			"gethomepage.dev/group":   "Tools",
		}, "Host(`a.example.com`)"),
		newIngressRoute("ns3", "zeta", map[string]string{
			"gethomepage.dev/enabled": "true",
			"gethomepage.dev/name":    "Zeta",
			"gethomepage.dev/group":   "Ops",
		}, "Host(`z.example.com`)"),
	)

	merged := NewMergedLinkSource(NewIngressLinkSource(ingress), NewIngressRouteLinkSource(routes)).Links()
	want := []Link{
		{Namespace: "ns3", Name: "Zeta", Group: "Ops", URL: "https://z.example.com/"},
		{Namespace: "ns", Name: "App", Group: "Tools", URL: "https://a.example.com/"},
	}
	if !reflect.DeepEqual(merged, want) {
		t.Fatalf("got %+v want %+v", merged, want)
	}
}

func TestMergedLinkSourceCRDAbsent(t *testing.T) {
	// Sans CRD, la source IngressRoute n'est pas ajoutée : seules les Ingress restent.
	ingress := newLister(t, newIngress("app", map[string]string{
		"gethomepage.dev/enabled": "true",
		"gethomepage.dev/name":    "App",
	}, "a.example.com"))
	got := NewMergedLinkSource(NewIngressLinkSource(ingress)).Links()
	want := []Link{{Namespace: "ns", Name: "App", URL: "https://a.example.com/"}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v want %+v", got, want)
	}
}

// newDiscovery construit une discovery factice exposant les groupes donnés.
func newDiscovery(resources ...*metav1.APIResourceList) discovery.DiscoveryInterface {
	client := fake.NewSimpleClientset()
	fd := client.Discovery().(*fakediscovery.FakeDiscovery)
	fd.Resources = resources
	return fd
}

func TestIngressRouteAvailable(t *testing.T) {
	tests := []struct {
		name string
		disc discovery.DiscoveryInterface
		want bool
	}{
		{
			name: "CRD absent",
			disc: newDiscovery(&metav1.APIResourceList{GroupVersion: "networking.k8s.io/v1"}),
			want: false,
		},
		{
			name: "groupe traefik sans ingressroutes",
			disc: newDiscovery(&metav1.APIResourceList{
				GroupVersion: "traefik.io/v1alpha1",
				APIResources: []metav1.APIResource{{Name: "ingressroutetcps"}},
			}),
			want: false,
		},
		{
			name: "CRD présent",
			disc: newDiscovery(&metav1.APIResourceList{
				GroupVersion: "traefik.io/v1alpha1",
				APIResources: []metav1.APIResource{{Name: "ingressroutes"}},
			}),
			want: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := IngressRouteAvailable(tt.disc)
			if err != nil {
				t.Fatalf("erreur inattendue: %v", err)
			}
			if got != tt.want {
				t.Fatalf("available=%v want %v", got, tt.want)
			}
		})
	}
}
