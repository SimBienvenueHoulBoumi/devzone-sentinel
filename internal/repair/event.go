package repair

import (
	"context"
	"log/slog"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	"github.com/SimBienvenueHoulBoumi/devzone-sentinel/internal/watch"
)

// KubeEventRecorder creates Kubernetes Events on target objects.
type KubeEventRecorder struct {
	client kubernetes.Interface
}

// NewKubeEventRecorder creates a KubeEventRecorder.
func NewKubeEventRecorder(client kubernetes.Interface) *KubeEventRecorder {
	return &KubeEventRecorder{client: client}
}

// Event creates a Kubernetes event in the object's namespace.
func (r *KubeEventRecorder) Event(key watch.AppKey, eventType, reason, message string) {
	now := time.Now().UTC()
	_, err := r.client.CoreV1().Events(key.Namespace).Create(context.Background(), &corev1.Event{
		ObjectMeta: metav1.ObjectMeta{
			GenerateName: "sentinel-",
			Namespace:    key.Namespace,
		},
		InvolvedObject: corev1.ObjectReference{
			Kind:      key.Kind,
			Namespace: key.Namespace,
			Name:      key.Name,
		},
		Type:           eventType,
		Reason:         reason,
		Message:        message,
		FirstTimestamp: metav1.NewTime(now),
		LastTimestamp:  metav1.NewTime(now),
		Source:         corev1.EventSource{Component: "devzone-sentinel"},
	}, metav1.CreateOptions{})
	if err != nil {
		slog.Default().Error("failed to create event", "kind", key.Kind, "namespace", key.Namespace, "name", key.Name, "reason", reason, "err", err)
	}
}
