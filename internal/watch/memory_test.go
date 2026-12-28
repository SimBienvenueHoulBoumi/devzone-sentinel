package watch

import (
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func TestEvaluateTellsAnOutOfMemoryCrash(t *testing.T) {
	sts := &appsv1.StatefulSet{ObjectMeta: metav1.ObjectMeta{Namespace: "gitlab", Name: "web"}}
	for reason, want := range map[string]bool{"OOMKilled": true, "Error": false} {
		pod := corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: "gitlab", Name: "web-0",
			OwnerReferences: []metav1.OwnerReference{{Kind: "StatefulSet", Name: "web"}}}}
		pod.Status.ContainerStatuses = []corev1.ContainerStatus{{
			State:                corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: ReasonCrashLoopBackOff}},
			LastTerminationState: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{Reason: reason}},
		}}
		if s := Evaluate(sts, []corev1.Pod{pod}, nil, time.Now(), time.Minute); s.Healthy || s.OutOfMemory != want {
			t.Errorf("%s: %+v", reason, s)
		}
	}
}
