package localreg

import (
	"context"
	"io"
	"log/slog"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/SimBienvenueHoulBoumi/devzone-sentinel/internal/clusters"
)

func setup(t *testing.T, now *time.Time) (*Keeper, *clusters.Registry, *fake.Clientset) {
	t.Helper()
	kube := fake.NewSimpleClientset(
		&corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: clusters.DefaultConfigMapName, Namespace: "devzone"}},
		&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "sentinel-local-registration", Namespace: "devzone"}},
	)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	reg := clusters.NewRegistry(clusters.NewStore(kube, "devzone", "", log), nil, log, func() time.Time { return *now })
	k := &Keeper{Registry: reg, Secrets: kube.CoreV1().Secrets("devzone"), SecretName: "sentinel-local-registration",
		Name: "devzone", Environment: "dev", Log: log}
	return k, reg, kube
}

func token(t *testing.T, kube *fake.Clientset) string {
	t.Helper()
	s, err := kube.CoreV1().Secrets("devzone").Get(context.Background(), "sentinel-local-registration", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	return string(s.Data[TokenKey])
}

func TestTheOwnerGetsAValidTokenUntilTheAgentRegisters(t *testing.T) {
	now := time.Date(2026, 12, 26, 20, 0, 0, 0, time.UTC)
	k, reg, kube := setup(t, &now)
	ctx := context.Background()
	if err := k.Sync(ctx); err != nil {
		t.Fatal(err)
	}
	first := token(t, kube)
	if first == "" {
		t.Fatal("no token written")
	}
	now = now.Add(30 * time.Minute)
	_ = k.Sync(ctx)
	if token(t, kube) != first {
		t.Error("a token still valid 30 min was replaced")
	}
	now = now.Add(15 * time.Minute) // 15 min restantes, moins que minLeft
	_ = k.Sync(ctx)
	second := token(t, kube)
	if second == "" || second == first {
		t.Fatal("a token close to expiry was not renewed")
	}
	if _, _, err := reg.Exchange(ctx, second, clusters.AgentInfo{KubeVersion: "v1.33.1"}); err != nil {
		t.Fatalf("the agent cannot register with the owner token: %v", err)
	}
	_ = k.Sync(ctx)
	if token(t, kube) != "" {
		t.Error("token kept after the agent registered")
	}
	_ = k.Sync(ctx)
	if token(t, kube) != "" {
		t.Error("a new registration was created for a registered cluster")
	}
}
