package portal

import (
	"testing"

	netv1 "k8s.io/api/networking/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/informers"
	"k8s.io/client-go/kubernetes/fake"
)

func TestIngressLinkSource(t *testing.T) {
	pathType := netv1.PathTypePrefix
	ing := &netv1.Ingress{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: "ns",
			Name:      "app",
			Annotations: map[string]string{
				"devzone.sentinel/name":        "My App",
				"devzone.sentinel/description": "Desc",
				"devzone.sentinel/group":       "Tools",
			},
		},
		Spec: netv1.IngressSpec{Rules: []netv1.IngressRule{{Host: "app.example.com", IngressRuleValue: netv1.IngressRuleValue{HTTP: &netv1.HTTPIngressRuleValue{Paths: []netv1.HTTPIngressPath{{Path: "/x", PathType: &pathType}}}}}}},
	}
	skip := &netv1.Ingress{ObjectMeta: metav1.ObjectMeta{Namespace: "ns", Name: "skip"}}
	client := fake.NewSimpleClientset(ing, skip)
	factory := informers.NewSharedInformerFactory(client, 0)
	lister := factory.Networking().V1().Ingresses().Lister()
	factory.Start(nil)
	factory.WaitForCacheSync(nil)

	src := NewIngressLinkSource(lister)
	links := src.Links()
	if len(links) != 1 {
		t.Fatalf("len=%d want 1", len(links))
	}
	got := links[0]
	if got.Name != "My App" || got.Description != "Desc" || got.Group != "Tools" || got.URL != "https://app.example.com/x" {
		t.Fatalf("unexpected link: %+v", got)
	}
}
