package repair

import (
	"github.com/SimBienvenueHoulBoumi/devzone-sentinel/internal/watch"
)

// Cause dit pourquoi une cible est en panne ; les valeurs sont un contrat avec la console, qui les traduit.
type Cause string

const (
	CauseCrash        Cause = "crash"
	CauseNotReady     Cause = "not_ready"
	CauseImageMissing Cause = "image_missing"
	CauseOutOfMemory  Cause = "out_of_memory"
	CauseOutOfSync    Cause = "out_of_sync"
	CauseDiskFull     Cause = "disk_full"
)

// Cibles qui ne sont pas des charges : un module (Application Argo CD) et un nœud.
const (
	KindModule = "Module"
	KindNode   = "Node"
)

// plan : l'action qui répond à une cause, et si elle peut partir sans accord. Seules les actions qui ne changent
// ni version, ni réglage, ni données sont automatiques.
type plan struct {
	action    Action
	automatic bool
}

var plans = map[Cause]plan{
	CauseCrash:        {ActionRestart, true},
	CauseNotReady:     {ActionRestart, true},
	CauseOutOfSync:    {ActionResync, true},
	CauseImageMissing: {ActionRollback, false},
	CauseOutOfMemory:  {ActionSetMemory, false},
	// Disque plein : le kubelet supprime déjà les images inutilisées ; au-delà, il faut une personne.
	CauseDiskFull: {},
}

// planFor renvoie l'action qui répond à la cause sur cette cible ; sans action, seule l'alerte est possible.
// Pourquoi une liste fermée (la même que dans l'agent) : un module qui garde des données (GitLab, Nexus) peut ne plus
// les relire avec une version précédente, et seules ces charges ont une limite de mémoire connue de devzone.
func (r *Repairer) planFor(cause Cause, key watch.AppKey) plan {
	p := plans[cause]
	console := key.Kind == watch.KindDeployment && key.Namespace == r.ownNamespace && (key.Name == "sentinel" || key.Name == "sentinel-web")
	gitlab := key == watch.AppKey{Kind: watch.KindStatefulSet, Namespace: "gitlab", Name: "devzone-gitlab"}
	if p.action == ActionRollback && !console || p.action == ActionSetMemory && !console && !gitlab {
		return plan{}
	}
	return p
}

// causeOf déduit la cause d'une charge en erreur.
func causeOf(s watch.AppState) Cause {
	switch {
	case s.OutOfMemory:
		return CauseOutOfMemory
	case s.Reason == watch.ReasonImagePullBackOff, s.Reason == watch.ReasonErrImagePull:
		return CauseImageMissing
	case s.Reason == watch.ReasonCrashLoopBackOff:
		return CauseCrash
	default:
		return CauseNotReady
	}
}
