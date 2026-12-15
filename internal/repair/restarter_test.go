package repair

import (
	"context"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/SimBienvenueHoulBoumi/devzone-sentinel/internal/watch"
)

func TestRestartDeploymentPatchesAnnotation(t *testing.T) {
	dep := &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Namespace: "ns", Name: "app"}}
	client := fake.NewSimpleClientset(dep)
	r := NewKubeRestarter(client)
	at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

	if err := r.Restart(context.Background(), watch.AppKey{Kind: watch.KindDeployment, Namespace: "ns", Name: "app"}, at); err != nil {
		t.Fatalf("Restart: %v", err)
	}

	got, err := client.AppsV1().Deployments("ns").Get(context.Background(), "app", metav1.GetOptions{})
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if got.Spec.Template.Annotations["kubectl.kubernetes.io/restartedAt"] != at.UTC().Format(time.RFC3339) {
		t.Fatalf("annotation missing: %#v", got.Spec.Template.Annotations)
	}
	// Ensure no delete action happened.
	for _, a := range client.Actions() {
		if a.GetVerb() == "delete" {
			t.Fatalf("unexpected delete action: %#v", a)
		}
	}
}

func TestRestartStatefulSetPatchesAnnotation(t *testing.T) {
	sts := &appsv1.StatefulSet{ObjectMeta: metav1.ObjectMeta{Namespace: "ns", Name: "db"}}
	client := fake.NewSimpleClientset(sts)
	r := NewKubeRestarter(client)
	at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

	if err := r.Restart(context.Background(), watch.AppKey{Kind: watch.KindStatefulSet, Namespace: "ns", Name: "db"}, at); err != nil {
		t.Fatalf("Restart: %v", err)
	}
	got, err := client.AppsV1().StatefulSets("ns").Get(context.Background(), "db", metav1.GetOptions{})
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if got.Spec.Template.Annotations["kubectl.kubernetes.io/restartedAt"] != at.UTC().Format(time.RFC3339) {
		t.Fatalf("annotation missing: %#v", got.Spec.Template.Annotations)
	}
}
