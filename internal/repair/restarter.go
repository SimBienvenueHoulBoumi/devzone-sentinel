package repair

import (
	"context"
	"fmt"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes"

	"github.com/SimBienvenueHoulBoumi/devzone-sentinel/internal/watch"
)

const restartedAtAnnotation = "kubectl.kubernetes.io/restartedAt"

// Restarter restarts an application.
type Restarter interface {
	Restart(ctx context.Context, key watch.AppKey, at time.Time) error
}

// KubeRestarter restarts workloads by patching the pod template annotation.
type KubeRestarter struct {
	client kubernetes.Interface
}

// NewKubeRestarter creates a KubeRestarter.
func NewKubeRestarter(client kubernetes.Interface) *KubeRestarter {
	return &KubeRestarter{client: client}
}

// Restart triggers a rollout restart by patching only the restart annotation.
func (r *KubeRestarter) Restart(ctx context.Context, key watch.AppKey, at time.Time) error {
	patch := []byte(fmt.Sprintf(`{"spec":{"template":{"metadata":{"annotations":{%q:%q}}}}}`,
		restartedAtAnnotation, at.UTC().Format(time.RFC3339)))
	switch key.Kind {
	case watch.KindDeployment:
		_, err := r.client.AppsV1().Deployments(key.Namespace).Patch(ctx, key.Name, types.StrategicMergePatchType, patch, metav1.PatchOptions{})
		return err
	case watch.KindStatefulSet:
		_, err := r.client.AppsV1().StatefulSets(key.Namespace).Patch(ctx, key.Name, types.StrategicMergePatchType, patch, metav1.PatchOptions{})
		return err
	default:
		return fmt.Errorf("unsupported kind %q", key.Kind)
	}
}
