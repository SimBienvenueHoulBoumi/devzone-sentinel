package deploy

import (
	"context"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"
)

func TestValuesPath(t *testing.T) {
	if got := ValuesPath("devzone-apps", "shop-api"); got != "apps/devzone-apps/shop-api/values.yaml" {
		t.Errorf("ValuesPath = %q", got)
	}
}

func TestRenderValuesIsDeterministicAndComplete(t *testing.T) {
	req := validRequest()
	first, err := RenderValues(req, "devzone.internal")
	if err != nil {
		t.Fatalf("RenderValues: %v", err)
	}
	second, err := RenderValues(req, "devzone.internal")
	if err != nil {
		t.Fatalf("RenderValues: %v", err)
	}
	if string(first) != string(second) {
		t.Error("le rendu doit être déterministe")
	}
	out := string(first)
	for _, want := range []string{
		"image: harbor.devzone.internal/shop/api:1.2.3",
		"port: 8080",
		"replicas: 2",
		"role: portail",
		"cpu: 500m",
		"memory: 512Mi",
		"host: shop-api.devzone.internal",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("values.yaml sans %q :\n%s", want, out)
		}
	}
}

func TestRenderValuesUsesConfiguredDomain(t *testing.T) {
	out, err := RenderValues(validRequest(), "exemple.lan")
	if err != nil {
		t.Fatalf("RenderValues: %v", err)
	}
	if !strings.Contains(string(out), "host: shop-api.exemple.lan") {
		t.Errorf("domaine non appliqué :\n%s", out)
	}
}

func TestClusterInfo(t *testing.T) {
	ready := corev1.NodeCondition{Type: corev1.NodeReady, Status: corev1.ConditionTrue}
	notReady := corev1.NodeCondition{Type: corev1.NodeReady, Status: corev1.ConditionFalse}
	alloc := corev1.ResourceList{
		corev1.ResourceCPU:    resource.MustParse("3"),
		corev1.ResourceMemory: resource.MustParse("4Gi"),
	}
	client := fake.NewSimpleClientset(
		&corev1.Node{
			ObjectMeta: metav1.ObjectMeta{Name: "node-1"},
			Status:     corev1.NodeStatus{Conditions: []corev1.NodeCondition{ready}, Allocatable: alloc},
		},
		&corev1.Node{
			ObjectMeta: metav1.ObjectMeta{Name: "node-2"},
			Status:     corev1.NodeStatus{Conditions: []corev1.NodeCondition{notReady}, Allocatable: alloc},
		},
	)

	info, err := NewClusterReader("devzone", client).Info(context.Background())
	if err != nil {
		t.Fatalf("Info: %v", err)
	}
	if info.Name != "devzone" || !info.Connected {
		t.Errorf("cluster inattendu : %+v", info)
	}
	if info.Version == "" {
		t.Error("version attendue non vide")
	}
	if len(info.Nodes) != 2 {
		t.Fatalf("nœuds = %d, attendu 2", len(info.Nodes))
	}
	byName := map[string]NodeInfo{}
	for _, n := range info.Nodes {
		byName[n.Name] = n
	}
	if !byName["node-1"].Ready || byName["node-2"].Ready {
		t.Errorf("état Ready inattendu : %+v", info.Nodes)
	}
	if byName["node-1"].CPU != "3" || byName["node-1"].Memory != "4Gi" {
		t.Errorf("allocatables inattendus : %+v", byName["node-1"])
	}
}
