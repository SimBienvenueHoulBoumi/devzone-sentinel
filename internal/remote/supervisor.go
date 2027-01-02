package remote

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/SimBienvenueHoulBoumi/devzone-sentinel/internal/clusters"
	"github.com/SimBienvenueHoulBoumi/devzone-sentinel/internal/events"
	"github.com/SimBienvenueHoulBoumi/devzone-sentinel/internal/metrics"
	"github.com/SimBienvenueHoulBoumi/devzone-sentinel/internal/saturation"
	"github.com/SimBienvenueHoulBoumi/devzone-sentinel/internal/watch"
)

const (
	// Interval : un rapport par minute et par cluster suffit à voir une panne sans charger le lien.
	Interval = time.Minute
	// FreshFor : au-delà, l'état n'est plus servi. Une vieille mesure passerait pour l'état présent.
	FreshFor = 5 * time.Minute
	// eventCapacity : journal d'un cluster distant, en mémoire seulement.
	eventCapacity = 500
)

// Raisons pour lesquelles un cluster ne peut pas être montré.
var (
	ErrUnknown     = errors.New("unknown cluster")
	ErrAgentTooOld = errors.New("the agent does not report the state of its cluster")
	ErrNoData      = errors.New("no recent report")
)

// Registry donne les clusters enregistrés (implémenté par clusters.Registry).
type Registry interface {
	List(ctx context.Context) ([]clusters.View, error)
}

// Asker demande un rapport à l'agent d'un cluster (implémenté par audit.Service).
type Asker interface {
	RequestSupervision(ctx context.Context, clusterID string) error
}

// Options reprend les règles du cluster de la console : une panne est la même partout.
type Options struct {
	NotReadyAfter     time.Duration
	Retention         time.Duration
	SaturationPercent float64
	SaturationSamples int
}

// Cluster est ce qui est su d'un cluster distant.
type Cluster struct {
	Apps    *watch.Store
	Metrics *metrics.Store
	Events  *events.Bus

	// mu sérialise les rapports d'un même cluster.
	mu       sync.Mutex
	detector *saturation.Detector
	// received : dernier rapport reçu, protégé par Supervisor.mu.
	received time.Time
}

// Supervisor demande les rapports et garde l'état de chaque cluster distant, en mémoire.
type Supervisor struct {
	registry Registry
	asker    Asker
	opts     Options
	log      *slog.Logger
	now      func() time.Time

	mu       sync.Mutex
	clusters map[string]*Cluster
}

// New crée un superviseur. Un now nil utilise l'horloge du système.
func New(registry Registry, asker Asker, opts Options, log *slog.Logger, now func() time.Time) *Supervisor {
	if log == nil {
		log = slog.Default()
	}
	if now == nil {
		now = time.Now
	}
	return &Supervisor{registry: registry, asker: asker, opts: opts, log: log, now: now, clusters: map[string]*Cluster{}}
}

// Run demande un rapport à chaque cluster distant toutes les Interval, jusqu'à l'annulation de ctx.
func (s *Supervisor) Run(ctx context.Context) {
	ticker := time.NewTicker(Interval)
	defer ticker.Stop()
	for {
		s.Ask(ctx)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// Ask demande un rapport à chaque cluster distant connecté, et oublie ceux qui ont quitté le registre.
func (s *Supervisor) Ask(ctx context.Context) {
	views, err := s.registry.List(ctx)
	if err != nil {
		// Le registre peut être illisible un instant : l'état connu reste, et vieillira s'il le faut.
		s.log.Warn("remote clusters not read", "err", err)
		return
	}
	known := map[string]bool{}
	for _, v := range views {
		if v.Current {
			continue
		}
		known[v.ID] = true
		if v.Status != clusters.StatusConnected || !v.Supervision {
			continue
		}
		if err := s.asker.RequestSupervision(ctx, v.ID); err != nil {
			s.log.Warn("report not asked", "cluster", v.Name, "err", err)
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for id := range s.clusters {
		if !known[id] {
			delete(s.clusters, id)
		}
	}
}

// Get renvoie l'état d'un cluster distant. nil sans erreur : c'est le cluster de la console.
// Avec ErrNoData, le cluster est rendu quand même s'il a déjà parlé : son journal reste lisible.
func (s *Supervisor) Get(ctx context.Context, id string) (*Cluster, error) {
	views, err := s.registry.List(ctx)
	if err != nil {
		return nil, err
	}
	for _, v := range views {
		if v.ID != id {
			continue
		}
		if v.Current {
			return nil, nil
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		c := s.clusters[id]
		switch {
		case c != nil && s.now().Sub(c.received) < FreshFor:
			return c, nil
		case v.Status == clusters.StatusConnected && !v.Supervision:
			return c, ErrAgentTooOld
		default:
			return c, ErrNoData
		}
	}
	return nil, ErrUnknown
}

// Handle enregistre le rapport d'un cluster, déjà rattaché à une demande en cours.
func (s *Supervisor) Handle(clusterID string, raw json.RawMessage) error {
	var report Report
	if err := json.Unmarshal(raw, &report); err != nil {
		return ErrInvalidReport
	}
	if err := report.Validate(); err != nil {
		return err
	}
	now := s.now()
	s.mu.Lock()
	c := s.clusters[clusterID]
	if c == nil {
		c = s.newCluster(now)
		s.clusters[clusterID] = c
	}
	s.mu.Unlock()

	c.mu.Lock()
	defer c.mu.Unlock()
	c.observe(report.Workloads, now, s.opts.NotReadyAfter)
	c.measure(report, now)
	c.detector.Check()

	s.mu.Lock()
	c.received = now
	s.mu.Unlock()
	return nil
}

func (s *Supervisor) newCluster(now time.Time) *Cluster {
	store := metrics.NewStore(s.opts.Retention, Interval)
	bus := events.NewBus(eventCapacity, s.now)
	// Une seconde plus tôt : les mesures du premier rapport comptent.
	start := now.Add(-time.Second)
	return &Cluster{
		Apps:     watch.NewStore(),
		Metrics:  store,
		Events:   bus,
		detector: saturation.NewDetector(store, bus, s.opts.SaturationPercent, s.opts.SaturationSamples, Interval, start),
	}
}

// observe met à jour l'état des charges, publie ce qui change et retire celles qui ont disparu.
func (c *Cluster) observe(workloads []Workload, now time.Time, notReadyAfter time.Duration) {
	seen := make(map[watch.AppKey]bool, len(workloads))
	for _, w := range workloads {
		key := watch.AppKey{Kind: w.Kind, Namespace: w.Namespace, Name: w.Name}
		seen[key] = true
		prev, had := c.Apps.Get(key)
		var previous *watch.AppState
		if had {
			previous = &prev
		}
		state := watch.EvaluateCounts(watch.Counts{Key: key, Desired: w.Desired, Ready: w.Ready, Waiting: w.Reason,
			OutOfMemory: w.OutOfMemory}, previous, now, notReadyAfter)
		c.Apps.Update(state)
		if ev, ok := watch.Transition(prev, had, state); ok {
			c.Events.Publish(ev)
		}
	}
	for _, s := range c.Apps.Snapshot() {
		if seen[s.Key] {
			continue
		}
		c.Apps.Delete(s.Key)
		if ev, ok := watch.Deletion(s); ok {
			c.Events.Publish(ev)
		}
	}
}

// measure ajoute un point à chaque courbe, avec les mêmes clés que le collecteur du cluster de la console.
func (c *Cluster) measure(r Report, now time.Time) {
	add := func(metric, scope, name, unit string, value float64) {
		c.Metrics.Append(metrics.SeriesKey{Metric: metric, Scope: scope, Name: name, Unit: unit}, now, value)
	}
	for _, n := range r.Nodes {
		if n.CPUAllocatable <= 0 || n.MemoryAllocatable <= 0 {
			continue
		}
		add(metrics.MetricCPU, metrics.ScopeNode, n.Name, metrics.UnitPercent, n.CPU/n.CPUAllocatable*100)
		add(metrics.MetricMemory, metrics.ScopeNode, n.Name, metrics.UnitPercent, n.Memory/n.MemoryAllocatable*100)
	}
	type usage struct {
		cpu, memory, request float64
		measured             bool
	}
	namespaces := map[string]usage{}
	for _, a := range r.Apps {
		name := a.Namespace + "/" + a.Name
		add(metrics.MetricMemoryRequest, metrics.ScopeApp, name, metrics.UnitBytes, a.MemoryRequest)
		u := namespaces[a.Namespace]
		u.request += a.MemoryRequest
		if a.Measured {
			add(metrics.MetricCPU, metrics.ScopeApp, name, metrics.UnitMillicores, a.CPU)
			add(metrics.MetricMemory, metrics.ScopeApp, name, metrics.UnitBytes, a.Memory)
			u.cpu, u.memory, u.measured = u.cpu+a.CPU, u.memory+a.Memory, true
		}
		namespaces[a.Namespace] = u
	}
	for name, u := range namespaces {
		add(metrics.MetricMemoryRequest, metrics.ScopeNamespace, name, metrics.UnitBytes, u.request)
		if u.measured {
			add(metrics.MetricCPU, metrics.ScopeNamespace, name, metrics.UnitMillicores, u.cpu)
			add(metrics.MetricMemory, metrics.ScopeNamespace, name, metrics.UnitBytes, u.memory)
		}
	}
}
