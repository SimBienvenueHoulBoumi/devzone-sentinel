package watch

import (
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func TestEvaluateCrashLoopBackOff(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	dep := deployment("ns", "app", 1, 1)
	pods := []corev1.Pod{podWaiting("ns", "p1", "app-rs", ReasonCrashLoopBackOff, map[string]string{"app": "x"})}

	got := Evaluate(dep, pods, nil, now, 10*time.Minute)
	if got.Healthy {
		t.Fatalf("expected unhealthy")
	}
	if got.Reason != ReasonCrashLoopBackOff {
		t.Fatalf("reason = %q, want %q", got.Reason, ReasonCrashLoopBackOff)
	}
	if !got.Since.Equal(now) {
		t.Fatalf("since = %v, want %v", got.Since, now)
	}
}

func TestEvaluateImagePullBackOff(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	dep := deployment("ns", "app", 1, 0)
	pods := []corev1.Pod{podWaiting("ns", "p1", "app-rs", ReasonImagePullBackOff, nil)}

	got := Evaluate(dep, pods, nil, now, 10*time.Minute)
	if got.Reason != ReasonImagePullBackOff {
		t.Fatalf("reason = %q, want %q", got.Reason, ReasonImagePullBackOff)
	}
}

func TestEvaluateErrImagePull(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	dep := deployment("ns", "app", 1, 0)
	pods := []corev1.Pod{podWaiting("ns", "p1", "app-rs", ReasonErrImagePull, nil)}

	got := Evaluate(dep, pods, nil, now, 10*time.Minute)
	if got.Reason != ReasonErrImagePull {
		t.Fatalf("reason = %q, want %q", got.Reason, ReasonErrImagePull)
	}
}

func TestEvaluateNotReadyBeforeThreshold(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 5, 0, 0, time.UTC)
	dep := deployment("ns", "app", 2, 1)
	// Gap just appeared: previous was healthy.
	prev := &AppState{Key: keyOf(dep), Healthy: true, Since: now.Add(-time.Minute)}

	got := Evaluate(dep, nil, prev, now, 10*time.Minute)
	if !got.Healthy {
		t.Fatalf("expected healthy before threshold, got reason=%q", got.Reason)
	}
}

func TestEvaluateNotReadyAfterThreshold(t *testing.T) {
	gapStart := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	now := gapStart.Add(11 * time.Minute)
	dep := deployment("ns", "app", 2, 1)
	// Previous evaluation already recorded the pending gap start.
	prev := &AppState{Key: keyOf(dep), Healthy: true, Reason: reasonNotReadyPending, Since: gapStart}

	got := Evaluate(dep, nil, prev, now, 10*time.Minute)
	if got.Healthy {
		t.Fatalf("expected unhealthy after threshold")
	}
	if got.Reason != ReasonNotReady {
		t.Fatalf("reason = %q, want %q", got.Reason, ReasonNotReady)
	}
	// Since must reflect when the gap started, not now.
	if !got.Since.Equal(gapStart) {
		t.Fatalf("since = %v, want %v", got.Since, gapStart)
	}
}

func TestEvaluateBackToHealthy(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 20, 0, 0, time.UTC)
	dep := deployment("ns", "app", 1, 1)
	prev := &AppState{Key: keyOf(dep), Healthy: false, Reason: ReasonNotReady, Since: now.Add(-20 * time.Minute)}

	got := Evaluate(dep, nil, prev, now, 10*time.Minute)
	if !got.Healthy {
		t.Fatalf("expected healthy")
	}
	if !got.Since.Equal(now) {
		t.Fatalf("since = %v, want %v", got.Since, now)
	}
}

func TestEvaluatePodsAttachedByOwnerReplicaSet(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	dep := deployment("ns", "myapp", 1, 1)
	// Pod owned by ReplicaSet which is owned by Deployment.
	rsOwner := metav1.OwnerReference{Kind: "ReplicaSet", Name: "myapp-rs", Controller: boolPtr(true)}
	depOwner := metav1.OwnerReference{Kind: "Deployment", Name: "myapp", Controller: boolPtr(true)}
	_ = depOwner
	pod := podWaiting("ns", "p1", "myapp-rs", ReasonCrashLoopBackOff, map[string]string{"cnpg.io/cluster": "db"})
	pod.OwnerReferences = []metav1.OwnerReference{rsOwner}

	// Pod owned by different RS should be ignored.
	other := podWaiting("ns", "p2", "other-rs", ReasonCrashLoopBackOff, nil)
	other.OwnerReferences = []metav1.OwnerReference{{Kind: "ReplicaSet", Name: "other-rs", Controller: boolPtr(true)}}

	got := Evaluate(dep, []corev1.Pod{other, pod}, nil, now, 10*time.Minute)
	if got.Healthy {
		t.Fatalf("expected unhealthy from owned pod")
	}
	if got.PodLabels["cnpg.io/cluster"] != "db" {
		t.Fatalf("pod labels not captured: %#v", got.PodLabels)
	}
}

func TestEvaluateDaemonSet(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	ds := daemonSet("ns", "ds1", 3, 2)
	prev := &AppState{Key: keyOf(ds), Healthy: true, Reason: reasonNotReadyPending, Since: now.Add(-15 * time.Minute)}

	got := Evaluate(ds, nil, prev, now, 10*time.Minute)
	if got.Healthy {
		t.Fatalf("expected unhealthy daemonset")
	}
	if got.Reason != ReasonNotReady {
		t.Fatalf("reason = %q, want %q", got.Reason, ReasonNotReady)
	}
}

func keyOf(obj any) AppKey {
	switch o := obj.(type) {
	case *appsv1.Deployment:
		return AppKey{Kind: KindDeployment, Namespace: o.Namespace, Name: o.Name}
	case *appsv1.StatefulSet:
		return AppKey{Kind: KindStatefulSet, Namespace: o.Namespace, Name: o.Name}
	case *appsv1.DaemonSet:
		return AppKey{Kind: KindDaemonSet, Namespace: o.Namespace, Name: o.Name}
	default:
		return AppKey{}
	}
}

func deployment(ns, name string, desired, ready int32) *appsv1.Deployment {
	return &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name, Labels: map[string]string{"app": name}},
		Spec:       appsv1.DeploymentSpec{Replicas: &desired},
		Status:     appsv1.DeploymentStatus{ReadyReplicas: ready},
	}
}

func daemonSet(ns, name string, desired, ready int32) *appsv1.DaemonSet {
	return &appsv1.DaemonSet{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name},
		Status:     appsv1.DaemonSetStatus{DesiredNumberScheduled: desired, NumberReady: ready},
	}
}

func podWaiting(ns, name, rsName, reason string, labels map[string]string) corev1.Pod {
	return corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: ns,
			Name:      name,
			Labels:    labels,
			OwnerReferences: []metav1.OwnerReference{
				{Kind: "ReplicaSet", Name: rsName, Controller: boolPtr(true)},
			},
		},
		Status: corev1.PodStatus{
			ContainerStatuses: []corev1.ContainerStatus{{
				Name: "c",
				State: corev1.ContainerState{
					Waiting: &corev1.ContainerStateWaiting{Reason: reason},
				},
			}},
		},
	}
}

func boolPtr(v bool) *bool { return &v }

// A service put to sleep wants 0 replicas: it is not a failure, however long it lasts.
func TestEvaluateAsleepIsHealthy(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	dep := deployment("ns", "app", 0, 0)
	prev := &AppState{Key: keyOf(dep), Healthy: true, Reason: reasonNotReadyPending, Since: now.Add(-24 * time.Hour)}
	if got := Evaluate(dep, nil, prev, now, 10*time.Minute); !got.Healthy || got.Reason != "" {
		t.Errorf("state = %+v, want healthy", got)
	}
}
