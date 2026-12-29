package watch

import "time"

// App kinds watched by the sentinel.
const (
	KindDeployment  = "Deployment"
	KindStatefulSet = "StatefulSet"
	KindDaemonSet   = "DaemonSet"
)

// Error reasons reported in AppState.Reason.
const (
	ReasonCrashLoopBackOff = "CrashLoopBackOff"
	ReasonImagePullBackOff = "ImagePullBackOff"
	ReasonErrImagePull     = "ErrImagePull"
	ReasonNotReady         = "NotReady"
	// reasonNotReadyPending is internal: replicas missing but threshold not reached yet.
	reasonNotReadyPending = "NotReadyPending"
)

// AppKey identifies a watched application.
type AppKey struct {
	Kind      string
	Namespace string
	Name      string
}

// AppState is the current in-memory state of one application.
// Since is the start of the current state (healthy or not).
type AppState struct {
	Key         AppKey
	Healthy     bool
	Reason      string
	Since       time.Time
	Labels      map[string]string
	Annotations map[string]string
	// PodLabels are labels from a representative pod, used for exclusions (e.g. CNPG).
	PodLabels map[string]string
	// OutOfMemory : le dernier arrêt d'un conteneur en erreur vient d'un manque de mémoire.
	OutOfMemory bool
}
