package watch

import (
	"context"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	netv1 "k8s.io/api/networking/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/client-go/kubernetes/fake"
)

func TestWatcherUpdatesStoreAndNotifies(t *testing.T) {
	replicas := int32(1)
	dep := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Namespace: "ns", Name: "app"},
		Spec:       appsv1.DeploymentSpec{Replicas: &replicas},
		Status:     appsv1.DeploymentStatus{ReadyReplicas: 1},
	}
	client := fake.NewSimpleClientset(dep)
	store := NewStore()
	w := NewWatcher(client, store, 10*time.Minute)
	w.now = func() time.Time { return time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC) }
	sub := w.Subscribe()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go w.Run(ctx)

	select {
	case got := <-sub:
		if got.Key.Name != "app" || got.Key.Namespace != "ns" {
			t.Fatalf("unexpected key: %+v", got.Key)
		}
		if !got.Healthy {
			t.Fatalf("expected healthy state")
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("timeout waiting for notification")
	}

	s, ok := store.Get(AppKey{Kind: KindDeployment, Namespace: "ns", Name: "app"})
	if !ok || !s.Healthy {
		t.Fatalf("store state missing or unhealthy: %+v ok=%v", s, ok)
	}
}

func TestWatcherIngressLister(t *testing.T) {
	ing := &netv1.Ingress{ObjectMeta: metav1.ObjectMeta{Namespace: "ns", Name: "web"}}
	client := fake.NewSimpleClientset(ing)
	store := NewStore()
	w := NewWatcher(client, store, 10*time.Minute)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go w.Run(ctx)

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		list, _ := w.IngressLister().Ingresses("ns").List(labels.Everything())
		if len(list) == 1 && list[0].Name == "web" {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("ingress not observed")
}

// Un service cesse de répondre, puis plus rien ne bouge dans le cluster : il doit quand même être signalé.
func TestWatcherReportsABlockedServiceWithoutAnyEvent(t *testing.T) {
	replicas := int32(1)
	client := fake.NewSimpleClientset(&appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Namespace: "ns", Name: "app"},
		Spec:       appsv1.DeploymentSpec{Replicas: &replicas},
	})
	store := NewStore()
	w := NewWatcher(client, store, 50*time.Millisecond)
	w.recheckEvery = 10 * time.Millisecond
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go w.Run(ctx)

	key := AppKey{Kind: KindDeployment, Namespace: "ns", Name: "app"}
	for deadline := time.Now().Add(3 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		if s, ok := store.Get(key); ok && !s.Healthy && s.Reason == ReasonNotReady {
			return
		}
	}
	t.Fatal("blocked service never reported")
}
