package links

import (
	"reflect"
	"testing"

	netv1 "k8s.io/api/networking/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/informers"
	"k8s.io/client-go/kubernetes/fake"
	netlisters "k8s.io/client-go/listers/networking/v1"
)

// newIngress construit une Ingress de test avec les annotations et hôtes donnés.
func newIngress(name string, annotations map[string]string, hosts ...string) *netv1.Ingress {
	ing := &netv1.Ingress{
		ObjectMeta: metav1.ObjectMeta{Namespace: "ns", Name: name, Annotations: annotations},
	}
	for _, h := range hosts {
		ing.Spec.Rules = append(ing.Spec.Rules, netv1.IngressRule{Host: h})
	}
	return ing
}

// newLister alimente un informer avec les Ingress données et retourne son lister.
func newLister(t *testing.T, ings ...*netv1.Ingress) netlisters.IngressLister {
	t.Helper()
	objs := make([]runtime.Object, 0, len(ings))
	for _, ing := range ings {
		objs = append(objs, ing)
	}
	client := fake.NewSimpleClientset(objs...)
	factory := informers.NewSharedInformerFactory(client, 0)
	lister := factory.Networking().V1().Ingresses().Lister()
	stop := make(chan struct{})
	t.Cleanup(func() { close(stop) })
	factory.Start(stop)
	factory.WaitForCacheSync(stop)
	return lister
}

func TestIngressLinkSource(t *testing.T) {
	tests := []struct {
		name    string
		ingress []*netv1.Ingress
		want    []Link
	}{
		{
			name: "kept with https href",
			ingress: []*netv1.Ingress{newIngress("app", map[string]string{
				"gethomepage.dev/enabled":     "true",
				"gethomepage.dev/name":        "My App",
				"gethomepage.dev/description": "Desc",
				"gethomepage.dev/group":       "Tools",
				"gethomepage.dev/href":        "https://app.example.com/x",
			}, "other.example.com")},
			want: []Link{{Namespace: "ns", Name: "My App", Description: "Desc", Group: "Tools", URL: "https://app.example.com/x"}},
		},
		{
			name: "fallback to the root host when href is missing",
			ingress: []*netv1.Ingress{newIngress("app", map[string]string{
				"gethomepage.dev/enabled": "true",
				"gethomepage.dev/name":    "App",
			}, "app.example.com")},
			want: []Link{{Namespace: "ns", Name: "App", URL: "https://app.example.com/"}},
		},
		{
			name: "missing enabled ignored (2)",
			ingress: []*netv1.Ingress{newIngress("app", map[string]string{
				"gethomepage.dev/name": "App",
			}, "app.example.com")},
			want: []Link{},
		},
		{
			name: "enabled false ignoree",
			ingress: []*netv1.Ingress{newIngress("app", map[string]string{
				"gethomepage.dev/enabled": "false",
				"gethomepage.dev/name":    "App",
			}, "app.example.com")},
			want: []Link{},
		},
		{
			name: "empty name ignored",
			ingress: []*netv1.Ingress{newIngress("app", map[string]string{
				"gethomepage.dev/enabled": "true",
			}, "app.example.com")},
			want: []Link{},
		},
		{
			name: "http href falls back to the host",
			ingress: []*netv1.Ingress{newIngress("app", map[string]string{
				"gethomepage.dev/enabled": "true",
				"gethomepage.dev/name":    "App",
				"gethomepage.dev/href":    "http://x",
			}, "app.example.com")},
			want: []Link{{Namespace: "ns", Name: "App", URL: "https://app.example.com/"}},
		},
		{
			name: "neither host nor href ignored",
			ingress: []*netv1.Ingress{newIngress("app", map[string]string{
				"gethomepage.dev/enabled": "true",
				"gethomepage.dev/name":    "App",
			})},
			want: []Link{},
		},
		{
			name: "sorted by group then name",
			ingress: []*netv1.Ingress{
				newIngress("b", map[string]string{
					"gethomepage.dev/enabled": "true",
					"gethomepage.dev/name":    "Zeta",
					"gethomepage.dev/group":   "Ops",
				}, "z.example.com"),
				newIngress("c", map[string]string{
					"gethomepage.dev/enabled": "true",
					"gethomepage.dev/name":    "Alpha",
					"gethomepage.dev/group":   "Tools",
				}, "a.example.com"),
				newIngress("d", map[string]string{
					"gethomepage.dev/enabled": "true",
					"gethomepage.dev/name":    "Beta",
					"gethomepage.dev/group":   "Ops",
				}, "b.example.com"),
			},
			want: []Link{
				{Namespace: "ns", Name: "Beta", Group: "Ops", URL: "https://b.example.com/"},
				{Namespace: "ns", Name: "Zeta", Group: "Ops", URL: "https://z.example.com/"},
				{Namespace: "ns", Name: "Alpha", Group: "Tools", URL: "https://a.example.com/"},
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			src := NewIngressLinkSource(newLister(t, tt.ingress...))
			got := src.Links()
			if len(got) != len(tt.want) {
				t.Fatalf("len=%d want %d: %+v", len(got), len(tt.want), got)
			}
			for i := range tt.want {
				if !reflect.DeepEqual(got[i], tt.want[i]) {
					t.Fatalf("link[%d]=%+v want %+v", i, got[i], tt.want[i])
				}
			}
		})
	}
}
