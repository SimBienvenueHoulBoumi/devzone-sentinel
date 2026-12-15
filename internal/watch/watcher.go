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
)

// Watcher watches cluster workloads and keeps a Store up to date.
type Watcher struct {
	store         *Store
	notReadyAfter time.Duration
	now           func() time.Time

	factory   informers.SharedInformerFactory
	depLister appslisters.DeploymentLister
	stsLister appslisters.StatefulSetLister
	dsLister  appslisters.DaemonSetLister
	podLister corelisters.PodLister
	ingLister netlisters.IngressLister

	subsMu sync.Mutex
	subs   []chan AppState
}

// NewWatcher creates a Watcher. Call Run to start informers.
func NewWatcher(client kubernetes.Interface, store *Store, notReadyAfter time.Duration) *Watcher {
	factory := informers.NewSharedInformerFactory(client, 0)
	w := &Watcher{
		store:         store,
		notReadyAfter: notReadyAfter,
		now:           time.Now,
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
		DeleteFunc: func(obj any) { w.onDeployment(obj) },
	})
	factory.Apps().V1().StatefulSets().Informer().AddEventHandler(cache.ResourceEventHandlerFuncs{
		AddFunc:    func(obj any) { w.onStatefulSet(obj) },
		UpdateFunc: func(_, obj any) { w.onStatefulSet(obj) },
		DeleteFunc: func(obj any) { w.onStatefulSet(obj) },
	})
	factory.Apps().V1().DaemonSets().Informer().AddEventHandler(cache.ResourceEventHandlerFuncs{
		AddFunc:    func(obj any) { w.onDaemonSet(obj) },
		UpdateFunc: func(_, obj any) { w.onDaemonSet(obj) },
		DeleteFunc: func(obj any) { w.onDaemonSet(obj) },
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
	<-ctx.Done()
	return nil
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

func (w *Watcher) apply(state AppState) {
	changed := w.store.Update(state)
	if !changed {
		return
	}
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
