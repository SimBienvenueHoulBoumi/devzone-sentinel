package watch

import (
	"strings"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
)

// Evaluate computes the current state of an application.
// It is pure: no API calls, no clock reads.
// pods should contain pods from the same namespace; only pods owned by obj are considered.
func Evaluate(obj any, pods []corev1.Pod, previous *AppState, now time.Time, notReadyAfter time.Duration) AppState {
	key, desired, ready, labels, annotations := appInfo(obj)
	owned := filterOwnedPods(key, pods)
	state := EvaluateCounts(Counts{Key: key, Desired: desired, Ready: ready, Waiting: waitingReason(owned),
		OutOfMemory: outOfMemory(owned)}, previous, now, notReadyAfter)
	state.Labels, state.Annotations, state.PodLabels = labels, annotations, representativePodLabels(owned)
	return state
}

// Counts est ce qu'il faut savoir d'une application pour juger son état, d'où que cela vienne.
type Counts struct {
	Key            AppKey
	Desired, Ready int32
	// Waiting : raison d'attente d'un conteneur en erreur, vide s'il n'y en a pas.
	Waiting     string
	OutOfMemory bool
}

// EvaluateCounts juge l'état d'une application. Pourquoi à part : un cluster distant suit les mêmes règles que celui de
// la console, alors que seul son agent voit ses pods.
func EvaluateCounts(c Counts, previous *AppState, now time.Time, notReadyAfter time.Duration) AppState {
	state := AppState{Key: c.Key, Healthy: true, Since: now}

	// Immediate error: bad container wait reason.
	if reason := c.Waiting; reason != "" {
		state.Healthy = false
		state.Reason = reason
		state.Since = now
		state.OutOfMemory = reason == ReasonCrashLoopBackOff && c.OutOfMemory
		// Preserve Since if already in same error state.
		if previous != nil && !previous.Healthy && previous.Reason == reason {
			state.Since = previous.Since
		}
		return state
	}

	if c.Ready >= c.Desired {
		return state
	}

	// NotReady gap exists. Compute when it started.
	gapStart := now
	if previous != nil {
		switch {
		case !previous.Healthy && previous.Reason == ReasonNotReady:
			gapStart = previous.Since
		case previous.Healthy && previous.Reason == reasonNotReadyPending:
			// Gap was already pending; keep the original start.
			gapStart = previous.Since
		case previous.Healthy:
			// Gap just appeared now (transition from healthy).
			gapStart = now
		}
	}

	if now.Sub(gapStart) >= notReadyAfter {
		state.Healthy = false
		state.Reason = ReasonNotReady
		state.Since = gapStart
		return state
	}

	// Gap exists but threshold not reached yet: still reported as healthy.
	// Keep gapStart so the next evaluation can measure the full gap duration.
	state.Healthy = true
	state.Reason = reasonNotReadyPending
	state.Since = gapStart
	return state
}

func appInfo(obj any) (key AppKey, desired, ready int32, labels, annotations map[string]string) {
	switch o := obj.(type) {
	case *appsv1.Deployment:
		var d int32 = 1
		if o.Spec.Replicas != nil {
			d = *o.Spec.Replicas
		}
		return AppKey{Kind: KindDeployment, Namespace: o.Namespace, Name: o.Name}, d, o.Status.ReadyReplicas, o.Labels, o.Annotations
	case *appsv1.StatefulSet:
		var d int32 = 1
		if o.Spec.Replicas != nil {
			d = *o.Spec.Replicas
		}
		return AppKey{Kind: KindStatefulSet, Namespace: o.Namespace, Name: o.Name}, d, o.Status.ReadyReplicas, o.Labels, o.Annotations
	case *appsv1.DaemonSet:
		return AppKey{Kind: KindDaemonSet, Namespace: o.Namespace, Name: o.Name}, o.Status.DesiredNumberScheduled, o.Status.NumberReady, o.Labels, o.Annotations
	default:
		return AppKey{}, 0, 0, nil, nil
	}
}

func filterOwnedPods(key AppKey, pods []corev1.Pod) []corev1.Pod {
	var out []corev1.Pod
	for i := range pods {
		if pods[i].Namespace != key.Namespace {
			continue
		}
		if podOwnedBy(pods[i], key) {
			out = append(out, pods[i])
		}
	}
	return out
}

func podOwnedBy(pod corev1.Pod, key AppKey) bool {
	for _, ref := range pod.OwnerReferences {
		if ref.Name == key.Name && ref.Kind == key.Kind {
			return true
		}
		// Deployment pods are owned by a ReplicaSet named <deployment>-<hash>.
		if key.Kind == KindDeployment && ref.Kind == "ReplicaSet" && strings.HasPrefix(ref.Name, key.Name+"-") {
			return true
		}
	}
	return false
}

func representativePodLabels(pods []corev1.Pod) map[string]string {
	for i := range pods {
		if len(pods[i].Labels) > 0 {
			return pods[i].Labels
		}
	}
	return nil
}

func waitingReason(pods []corev1.Pod) string {
	for i := range pods {
		for _, cs := range pods[i].Status.ContainerStatuses {
			if r := badWaitingReason(cs); r != "" {
				return r
			}
		}
		for _, cs := range pods[i].Status.InitContainerStatuses {
			if r := badWaitingReason(cs); r != "" {
				return r
			}
		}
	}
	return ""
}

// outOfMemory : un conteneur qui attend de repartir a été arrêté par manque de mémoire.
func outOfMemory(pods []corev1.Pod) bool {
	for i := range pods {
		for _, cs := range pods[i].Status.ContainerStatuses {
			if t := cs.LastTerminationState.Terminated; cs.State.Waiting != nil && t != nil && t.Reason == "OOMKilled" {
				return true
			}
		}
	}
	return false
}

func badWaitingReason(cs corev1.ContainerStatus) string {
	if cs.State.Waiting == nil {
		return ""
	}
	switch cs.State.Waiting.Reason {
	case ReasonCrashLoopBackOff, ReasonImagePullBackOff, ReasonErrImagePull:
		return cs.State.Waiting.Reason
	default:
		return ""
	}
}
