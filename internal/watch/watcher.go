package watch

import (
	"context"
	"fmt"
	"sync"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/client-go/informers"
	"k8s.io/client-go/kubernetes"
	appslisters "k8s.io/client-go/listers/apps/v1"
	corelisters "k8s.io/client-go/listers/core/v1"
	netlisters "k8s.io/client-go/listers/networking/v1"
	"k8s.io/client-go/tools/cache"

	"github.com/SimBienvenueHoulBoumi/devzone-sentinel/internal/events"
)

// recheckEvery : réévaluation même sans événement de Kubernetes. Sans elle, un service qui cesse de répondre pendant
// que rien d'autre ne bouge n'atteint jamais son délai et reste affiché sain. Lecture du cache local seulement.
const recheckEvery = 15 * time.Second

// Watcher watches cluster workloads and keeps a Store up to date.
type Watcher struct {
	store         *Store
	notReadyAfter time.Duration
	now           func() time.Time
	recheckEvery  time.Duration

	factory   informers.SharedInformerFactory
	depLister appslisters.DeploymentLister
	stsLister appslisters.StatefulSetLister
	dsLister  appslisters.DaemonSetLister
	podLister corelisters.PodLister
	ingLister netlisters.IngressLister

	subsMu sync.Mutex
	subs   []chan AppState

	// applyMu sérialise la lecture de l'état précédent, sa mise à jour et la publication de la transition.
	// Pourquoi : deux informers peuvent évaluer la même application ; sans verrou, une transition serait publiée deux fois.
	applyMu sync.Mutex
	// events reçoit les transitions santé/erreur ; nil désactive la publication.
	events events.Publisher
}

// WithEvents branche le bus d'événements. Sans lui, les transitions ne sont pas publiées.
// Pourquoi un setter : NewWatcher garde sa signature, utilisée par les tests existants.
func (w *Watcher) WithEvents(p events.Publisher) *Watcher {
	w.events = p
	return w
}

// NewWatcher creates a Watcher. Call Run to start informers.
func NewWatcher(client kubernetes.Interface, store *Store, notReadyAfter time.Duration) *Watcher {
	factory := informers.NewSharedInformerFactory(client, 0)
	w := &Watcher{
		store:         store,
		notReadyAfter: notReadyAfter,
		now:           time.Now,
		recheckEvery:  recheckEvery,
		factory:       factory,
		depLister:     factory.Apps().V1().Deployments().Lister(),
		stsLister:     factory.Apps().V1().StatefulSets().Lister(),
		dsLister:      factory.Apps().V1().DaemonSets().Lister(),
		podLister:     factory.Core().V1().Pods().Lister(),
		ingLister:     factory.Networking().V1().Ingresses().Lister(),
	}
	handler := cache.ResourceEventHandlerFuncs{
		AddFunc:    func(any) { w.handleChange() },
		UpdateFunc: func(any, any) { w.handleChange() },
		DeleteFunc: func(any) { w.handleChange() },
	}
	// Specific handlers to evaluate only impacted apps.
	factory.Apps().V1().Deployments().Informer().AddEventHandler(cache.ResourceEventHandlerFuncs{
		AddFunc:    func(obj any) { w.onDeployment(obj) },
		UpdateFunc: func(_, obj any) { w.onDeployment(obj) },
		DeleteFunc: func(obj any) { w.onDelete(obj) },
	})
	factory.Apps().V1().StatefulSets().Informer().AddEventHandler(cache.ResourceEventHandlerFuncs{
		AddFunc:    func(obj any) { w.onStatefulSet(obj) },
		UpdateFunc: func(_, obj any) { w.onStatefulSet(obj) },
		DeleteFunc: func(obj any) { w.onDelete(obj) },
	})
	factory.Apps().V1().DaemonSets().Informer().AddEventHandler(cache.ResourceEventHandlerFuncs{
		AddFunc:    func(obj any) { w.onDaemonSet(obj) },
		UpdateFunc: func(_, obj any) { w.onDaemonSet(obj) },
		DeleteFunc: func(obj any) { w.onDelete(obj) },
	})
	factory.Core().V1().Pods().Informer().AddEventHandler(handler)
	// Ingress informer is started by the factory; #4 reads it via IngressLister.
	_, _ = factory.Networking().V1().Ingresses().Informer().AddEventHandler(cache.ResourceEventHandlerFuncs{})
	return w
}

// Subscribe returns a channel that receives AppState on each transition.
func (w *Watcher) Subscribe() <-chan AppState {
	ch := make(chan AppState, 64)
	w.subsMu.Lock()
	w.subs = append(w.subs, ch)
	w.subsMu.Unlock()
	return ch
}

// IngressLister exposes ingresses watched for the portal (#4).
func (w *Watcher) IngressLister() netlisters.IngressLister {
	return w.ingLister
}

// Run starts informers and blocks until ctx is done.
func (w *Watcher) Run(ctx context.Context) error {
	w.factory.Start(ctx.Done())
	if !cache.WaitForCacheSync(ctx.Done(),
		w.factory.Apps().V1().Deployments().Informer().HasSynced,
		w.factory.Apps().V1().StatefulSets().Informer().HasSynced,
		w.factory.Apps().V1().DaemonSets().Informer().HasSynced,
		w.factory.Core().V1().Pods().Informer().HasSynced,
		w.factory.Networking().V1().Ingresses().Informer().HasSynced,
	) {
		return fmt.Errorf("cache sync failed")
	}
	// Initial evaluation.
	w.syncAll()
	ticker := time.NewTicker(w.recheckEvery)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
			w.syncAll()
			w.confirmAlerts()
		}
	}
}

// confirmAlerts clôt les alertes de charges qui ne sont plus en erreur, et rouvre celles qui manquent.
// Pourquoi sous applyMu : aucune transition ne doit passer entre la lecture des états et la comparaison.
func (w *Watcher) confirmAlerts() {
	bus, ok := w.events.(interface {
		Confirm(source string, kinds []events.Kind, open []events.Event, message string) (closed, opened int)
	})
	if !ok {
		return
	}
	w.applyMu.Lock()
	defer w.applyMu.Unlock()
	var open []events.Event
	for _, s := range w.store.Snapshot() {
		if !s.Healthy {
			open = append(open, unhealthyEvent(s))
		}
	}
	bus.Confirm(events.SourceSentinel, []events.Kind{events.KindAppUnhealthy}, open, "no longer failing")
}

// unhealthyEvent ouvre l'alerte d'une charge en erreur.
func unhealthyEvent(state AppState) events.Event {
	return events.Event{
		Source:   events.SourceSentinel,
		Kind:     events.KindAppUnhealthy,
		Severity: unhealthySeverity(state.Reason),
		Subject:  state.Key.Namespace + "/" + state.Key.Name,
		Message:  state.Key.Kind + " failing: " + state.Reason,
	}
}

func (w *Watcher) handleChange() {
	// Pod/other changes: re-evaluate all apps in all namespaces.
	// Simple and correct for devzone scale.
	w.syncAll()
}

func (w *Watcher) syncAll() {
	deps, _ := w.depLister.List(labels.Everything())
	for _, d := range deps {
		w.evaluateDeployment(d)
	}
	stss, _ := w.stsLister.List(labels.Everything())
	for _, s := range stss {
		w.evaluateStatefulSet(s)
	}
	dss, _ := w.dsLister.List(labels.Everything())
	for _, d := range dss {
		w.evaluateDaemonSet(d)
	}
}

// onDelete retire une application supprimée du magasin et clôt son alerte si elle était en erreur.
// Pourquoi : sans fin publiée, l'alerte d'une application supprimée resterait ouverte pour toujours
// (et ne serait jamais retirée par le ménage de l'activité).
func (w *Watcher) onDelete(obj any) {
	if tomb, ok := obj.(cache.DeletedFinalStateUnknown); ok {
		obj = tomb.Obj
	}
	key, _, _, _, _ := appInfo(obj)
	if key == (AppKey{}) {
		return
	}
	w.applyMu.Lock()
	defer w.applyMu.Unlock()
	prev, had := w.store.Delete(key)
	if !had || w.events == nil {
		return
	}
	if ev, ok := Deletion(prev); ok {
		w.events.Publish(ev)
	}
}

func (w *Watcher) onDeployment(obj any) {
	d, ok := obj.(*appsv1.Deployment)
	if !ok {
		return
	}
	w.evaluateDeployment(d)
}

func (w *Watcher) onStatefulSet(obj any) {
	s, ok := obj.(*appsv1.StatefulSet)
	if !ok {
		return
	}
	w.evaluateStatefulSet(s)
}

func (w *Watcher) onDaemonSet(obj any) {
	d, ok := obj.(*appsv1.DaemonSet)
	if !ok {
		return
	}
	w.evaluateDaemonSet(d)
}

func (w *Watcher) evaluateDeployment(dep *appsv1.Deployment) {
	pods := w.podsForNamespace(dep.Namespace)
	state := Evaluate(dep, pods, w.prev(AppKey{Kind: KindDeployment, Namespace: dep.Namespace, Name: dep.Name}), w.now(), w.notReadyAfter)
	w.apply(state)
}

func (w *Watcher) evaluateStatefulSet(sts *appsv1.StatefulSet) {
	pods := w.podsForNamespace(sts.Namespace)
	state := Evaluate(sts, pods, w.prev(AppKey{Kind: KindStatefulSet, Namespace: sts.Namespace, Name: sts.Name}), w.now(), w.notReadyAfter)
	w.apply(state)
}

func (w *Watcher) evaluateDaemonSet(ds *appsv1.DaemonSet) {
	pods := w.podsForNamespace(ds.Namespace)
	state := Evaluate(ds, pods, w.prev(AppKey{Kind: KindDaemonSet, Namespace: ds.Namespace, Name: ds.Name}), w.now(), w.notReadyAfter)
	w.apply(state)
}

func (w *Watcher) prev(key AppKey) *AppState {
	s, ok := w.store.Get(key)
	if !ok {
		return nil
	}
	return &s
}

func (w *Watcher) podsForNamespace(ns string) []corev1.Pod {
	list, err := w.podLister.Pods(ns).List(labels.Everything())
	if err != nil {
		return nil
	}
	out := make([]corev1.Pod, 0, len(list))
	for _, p := range list {
		out = append(out, *p)
	}
	return out
}

// apply enregistre l'état d'une application, publie sa transition éventuelle, puis notifie les abonnés.
// Pourquoi lire l'état précédent sous le verrou : la transition ne doit être comparée qu'à celui qui vient d'être remplacé.
func (w *Watcher) apply(state AppState) {
	w.applyMu.Lock()
	defer w.applyMu.Unlock()

	prev, had := w.store.Get(state.Key)
	changed := w.store.Update(state)
	if !changed {
		return
	}
	w.publishTransition(prev, had, state)

	w.subsMu.Lock()
	subs := append([]chan AppState(nil), w.subs...)
	w.subsMu.Unlock()
	for _, ch := range subs {
		select {
		case ch <- state:
		default:
		}
	}
}

// publishTransition publie un événement quand une application passe en erreur ou se rétablit.
func (w *Watcher) publishTransition(prev AppState, had bool, state AppState) {
	if w.events == nil {
		return
	}
	if ev, ok := Transition(prev, had, state); ok {
		w.events.Publish(ev)
	}
}

// Transition donne l'événement d'une application qui passe en erreur ou se rétablit.
// Pourquoi ignorer un simple changement de raison : passer de NotReady à CrashLoopBackOff reste une erreur déjà signalée.
// Une application vue pour la première fois en erreur est signalée : un démarrage sur un cluster déjà cassé doit l'afficher.
func Transition(prev AppState, had bool, state AppState) (events.Event, bool) {
	switch {
	case state.Healthy && had && !prev.Healthy:
		return recovery(state.Key, "restored"), true
	case !state.Healthy && (!had || prev.Healthy):
		return unhealthyEvent(state), true
	}
	return events.Event{}, false
}

// Deletion donne l'événement qui clôt l'alerte d'une application supprimée, si elle était en erreur.
func Deletion(prev AppState) (events.Event, bool) {
	if prev.Healthy {
		return events.Event{}, false
	}
	return recovery(prev.Key, "deleted"), true
}

func recovery(key AppKey, what string) events.Event {
	return events.Event{
		Source:   events.SourceSentinel,
		Kind:     events.KindAppRecovered,
		Severity: events.SeverityInfo,
		Subject:  key.Namespace + "/" + key.Name,
		Message:  key.Kind + " " + what,
	}
}

// unhealthySeverity donne la gravité d'une erreur d'application.
// Pourquoi : un NotReady peut être transitoire (rollout en cours), alors qu'un CrashLoopBackOff ou un échec de pull est une panne franche.
func unhealthySeverity(reason string) events.Severity {
	if reason == ReasonNotReady {
		return events.SeverityWarning
	}
	return events.SeverityCritical
}
