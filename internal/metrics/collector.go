package metrics

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
)

// Label standard d'application et label injecté par les ReplicaSets dans leurs pods.
const (
	appLabel     = "app.kubernetes.io/name"
	podHashLabel = "pod-template-hash"
)

// errMetricsAbsent signale que metrics-server n'est pas disponible : ce n'est pas une panne à répéter.
var errMetricsAbsent = errors.New("API metrics.k8s.io absente")

// usageJSON est la consommation brute telle que servie par metrics-server (ex. "250m", "1Gi").
type usageJSON struct {
	CPU    string `json:"cpu"`
	Memory string `json:"memory"`
}

// nodeMetricsJSON est la liste renvoyée par /apis/metrics.k8s.io/v1beta1/nodes.
type nodeMetricsJSON struct {
	Items []struct {
		Metadata struct {
			Name string `json:"name"`
		} `json:"metadata"`
		Usage usageJSON `json:"usage"`
	} `json:"items"`
}

// podMetricsJSON est la liste renvoyée par /apis/metrics.k8s.io/v1beta1/pods.
type podMetricsJSON struct {
	Items []struct {
		Metadata struct {
			Name      string `json:"name"`
			Namespace string `json:"namespace"`
		} `json:"metadata"`
		Containers []struct {
			Usage usageJSON `json:"usage"`
		} `json:"containers"`
	} `json:"items"`
}

// nodeAllocatable est la capacité qu'un nœud peut réellement distribuer aux pods.
type nodeAllocatable struct {
	cpuMillicores float64
	memoryBytes   float64
}

// Collector lit périodiquement l'usage des nœuds et des pods, puis l'enregistre dans le magasin.
type Collector struct {
	src      KubeSource
	store    *Store
	interval time.Duration
	logger   *slog.Logger
	now      func() time.Time
	// warned évite de répéter l'avertissement « API absente » à chaque cycle.
	warned bool
}

// NewCollector crée un collecteur. Un logger nil utilise le logger par défaut de slog.
func NewCollector(src KubeSource, store *Store, interval time.Duration, logger *slog.Logger) *Collector {
	if logger == nil {
		logger = slog.Default()
	}
	if interval <= 0 {
		interval = DefaultInterval
	}
	return &Collector{src: src, store: store, interval: interval, logger: logger, now: time.Now}
}

// Run collecte à chaque intervalle jusqu'à l'annulation de ctx.
// Pourquoi un cycle immédiat : les courbes démarrent sans attendre le premier intervalle.
func (c *Collector) Run(ctx context.Context) {
	ticker := time.NewTicker(c.interval)
	defer ticker.Stop()
	c.Collect(ctx)
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			c.Collect(ctx)
		}
	}
}

// Collect fait un cycle complet : nœuds puis pods, horodatés à la même heure.
// Pourquoi ne pas remonter d'erreur : une API de métriques absente ou en panne ne doit jamais faire tomber sentinel.
func (c *Collector) Collect(ctx context.Context) {
	now := c.now()
	c.collectNodes(ctx, now)
	c.collectPods(ctx, now)
	c.collectRecommendations(ctx, now)
}

// vpaPath liste les VerticalPodAutoscalers de tous les namespaces.
const vpaPath = "/apis/autoscaling.k8s.io/v1/verticalpodautoscalers"

// vpaListJSON est la partie utile de la liste des VPA : cible et mémoire recommandée par conteneur.
type vpaListJSON struct {
	Items []struct {
		Metadata struct {
			Namespace string `json:"namespace"`
		} `json:"metadata"`
		Spec struct {
			TargetRef struct {
				Name string `json:"name"`
			} `json:"targetRef"`
		} `json:"spec"`
		Status struct {
			Recommendation *struct {
				ContainerRecommendations []struct {
					Target map[string]string `json:"target"`
				} `json:"containerRecommendations"`
			} `json:"recommendation"`
		} `json:"status"`
	} `json:"items"`
}

// collectRecommendations enregistre la mémoire recommandée par le VPA, par namespace et par charge.
// Pourquoi silencieux si le VPA est absent ou non autorisé : c'est un module facultatif, pas une panne.
func (c *Collector) collectRecommendations(ctx context.Context, now time.Time) {
	raw, err := c.src.GetRaw(ctx, vpaPath)
	if err != nil {
		if !apierrors.IsNotFound(err) && !apierrors.IsForbidden(err) {
			c.logger.Warn("recommandations du VPA illisibles", "err", err)
		}
		return
	}
	var list vpaListJSON
	if err := json.Unmarshal(raw, &list); err != nil {
		c.logger.Warn("recommandations du VPA illisibles", "err", err)
		return
	}
	ns, apps := map[string]float64{}, map[string]float64{}
	for _, v := range list.Items {
		if v.Status.Recommendation == nil {
			continue
		}
		var total float64
		for _, cr := range v.Status.Recommendation.ContainerRecommendations {
			q, err := resource.ParseQuantity(cr.Target["memory"])
			if err != nil {
				continue
			}
			total += float64(q.Value())
		}
		ns[v.Metadata.Namespace] += total
		apps[v.Metadata.Namespace+"/"+v.Spec.TargetRef.Name] += total
	}
	for name, v := range ns {
		c.store.Append(SeriesKey{Metric: MetricMemoryRecommended, Scope: ScopeNamespace, Name: name, Unit: UnitBytes}, now, v)
	}
	for name, v := range apps {
		c.store.Append(SeriesKey{Metric: MetricMemoryRecommended, Scope: ScopeApp, Name: name, Unit: UnitBytes}, now, v)
	}
}

// collectNodes enregistre l'usage des nœuds, en pourcentage et en valeur brute, rapporté à l'allouable.
// Pourquoi l'allouable et non la capacité : c'est ce que le scheduler peut distribuer aux pods.
func (c *Collector) collectNodes(ctx context.Context, now time.Time) {
	var usage nodeMetricsJSON
	if err := c.fetchMetrics(ctx, nodeMetricsPath, &usage); err != nil {
		c.logFetchError("nœuds", err)
		return
	}
	nodes, err := c.src.ListNodes(ctx)
	if err != nil {
		c.logger.Warn("liste des nœuds impossible, usage des nœuds ignoré", "err", err)
		return
	}

	allocatable := make(map[string]nodeAllocatable, len(nodes))
	for _, n := range nodes {
		allocatable[n.Name] = nodeAllocatable{
			cpuMillicores: float64(n.Status.Allocatable.Cpu().MilliValue()),
			memoryBytes:   float64(n.Status.Allocatable.Memory().Value()),
		}
	}

	for _, item := range usage.Items {
		name := item.Metadata.Name
		alloc, ok := allocatable[name]
		// Un nœud sans allouable connu ne peut pas être rapporté en pourcentage : on l'ignore.
		if !ok || alloc.cpuMillicores <= 0 || alloc.memoryBytes <= 0 {
			continue
		}
		cpu, memory, err := parseUsage(item.Usage)
		if err != nil {
			c.logger.Warn("usage de nœud illisible, ignoré", "node", name, "err", err)
			continue
		}
		c.store.Append(SeriesKey{Metric: MetricCPU, Scope: ScopeNode, Name: name, Unit: UnitPercent}, now, cpu/alloc.cpuMillicores*100)
		c.store.Append(SeriesKey{Metric: MetricMemory, Scope: ScopeNode, Name: name, Unit: UnitPercent}, now, memory/alloc.memoryBytes*100)
		c.store.Append(SeriesKey{Metric: MetricCPU, Scope: ScopeNode, Name: name, Unit: UnitMillicores}, now, cpu)
		c.store.Append(SeriesKey{Metric: MetricMemory, Scope: ScopeNode, Name: name, Unit: UnitBytes}, now, memory)
	}
}

// collectPods agrège l'usage des pods par namespace et par application.
// Pourquoi lister les pods en plus des métriques : metrics.k8s.io ne porte pas les labels, qui servent à nommer l'application.
func (c *Collector) collectPods(ctx context.Context, now time.Time) {
	pods, err := c.src.ListPods(ctx)
	if err != nil {
		c.logger.Warn("liste des pods impossible, usage des pods ignoré", "err", err)
		return
	}
	// La mémoire déclarée ne dépend pas de metrics-server : elle est enregistrée même sans lui.
	c.appendRequests(now, pods)
	var usage podMetricsJSON
	if err := c.fetchMetrics(ctx, podMetricsPath, &usage); err != nil {
		c.logFetchError("pods", err)
		return
	}

	// Table « namespace/pod » -> nom d'application.
	apps := make(map[string]string, len(pods))
	for _, p := range pods {
		apps[p.Namespace+"/"+p.Name] = appName(p)
	}

	nsCPU, nsMem := map[string]float64{}, map[string]float64{}
	appCPU, appMem := map[string]float64{}, map[string]float64{}
	for _, item := range usage.Items {
		ns := item.Metadata.Namespace
		cpu, mem, err := sumContainers(item.Containers)
		if err != nil {
			c.logger.Warn("usage de pod illisible, ignoré", "namespace", ns, "pod", item.Metadata.Name, "err", err)
			continue
		}
		nsCPU[ns] += cpu
		nsMem[ns] += mem

		app, ok := apps[ns+"/"+item.Metadata.Name]
		// Pod disparu entre les deux lectures : on le range sous son propre nom plutôt que de le perdre.
		if !ok {
			app = item.Metadata.Name
		}
		// Le nom d'application est préfixé par le namespace : deux « api » dans deux namespaces restent distincts.
		key := ns + "/" + app
		appCPU[key] += cpu
		appMem[key] += mem
	}

	c.appendGroup(now, ScopeNamespace, nsCPU, nsMem)
	c.appendGroup(now, ScopeApp, appCPU, appMem)
}

// appendRequests enregistre la mémoire déclarée (requests) des pods actifs, par namespace et par application.
// Pourquoi les pods terminés sont exclus : ils ne réservent plus rien sur le nœud.
// Pourquoi une valeur nulle est gardée : un namespace qui ne déclare rien est justement ce qu'on veut voir.
func (c *Collector) appendRequests(now time.Time, pods []corev1.Pod) {
	ns, apps := map[string]float64{}, map[string]float64{}
	for _, p := range pods {
		if p.Status.Phase == corev1.PodSucceeded || p.Status.Phase == corev1.PodFailed {
			continue
		}
		var req float64
		for _, ct := range p.Spec.Containers {
			if q, ok := ct.Resources.Requests[corev1.ResourceMemory]; ok {
				req += float64(q.Value())
			}
		}
		ns[p.Namespace] += req
		apps[p.Namespace+"/"+appName(p)] += req
	}
	for name, v := range ns {
		c.store.Append(SeriesKey{Metric: MetricMemoryRequest, Scope: ScopeNamespace, Name: name, Unit: UnitBytes}, now, v)
	}
	for name, v := range apps {
		c.store.Append(SeriesKey{Metric: MetricMemoryRequest, Scope: ScopeApp, Name: name, Unit: UnitBytes}, now, v)
	}
}

// appendGroup enregistre les totaux d'un groupe (namespace ou application), en valeur brute.
// Pourquoi une fonction dédiée : les deux portées partagent exactement la même écriture.
func (c *Collector) appendGroup(now time.Time, scope string, cpu, mem map[string]float64) {
	for name, v := range cpu {
		c.store.Append(SeriesKey{Metric: MetricCPU, Scope: scope, Name: name, Unit: UnitMillicores}, now, v)
	}
	for name, v := range mem {
		c.store.Append(SeriesKey{Metric: MetricMemory, Scope: scope, Name: name, Unit: UnitBytes}, now, v)
	}
}

// fetchMetrics lit une liste de métriques brute et la décode dans out.
// Une API absente ou indisponible renvoie errMetricsAbsent après un seul avertissement ; les autres erreurs remontent.
func (c *Collector) fetchMetrics(ctx context.Context, path string, out any) error {
	raw, err := c.src.GetRaw(ctx, path)
	if err != nil {
		if apierrors.IsNotFound(err) || apierrors.IsServiceUnavailable(err) {
			c.warnAbsentOnce(err)
			return errMetricsAbsent
		}
		return err
	}
	return json.Unmarshal(raw, out)
}

// warnAbsentOnce journalise l'absence de metrics-server une seule fois.
// Pourquoi une seule fois : sans metrics-server, la même erreur reviendrait à chaque cycle et noierait les journaux.
func (c *Collector) warnAbsentOnce(err error) {
	if c.warned {
		return
	}
	c.warned = true
	c.logger.Warn("API metrics.k8s.io absente : metrics-server non installé ou indisponible, séries de métriques vides", "err", err)
}

// logFetchError journalise une erreur de lecture, sauf l'absence de l'API (déjà signalée une fois).
// Pourquoi séparer : une absence n'est pas une erreur à chaque cycle, une vraie panne doit rester visible.
func (c *Collector) logFetchError(source string, err error) {
	if errors.Is(err, errMetricsAbsent) {
		return
	}
	c.logger.Warn("lecture des métriques impossible", "source", source, "err", err)
}

// sumContainers additionne l'usage de tous les conteneurs d'un pod.
// Pourquoi additionner : un pod consomme la somme de ses conteneurs (sidecars compris).
func sumContainers(containers []struct {
	Usage usageJSON `json:"usage"`
}) (float64, float64, error) {
	var cpu, mem float64
	for _, ct := range containers {
		c, m, err := parseUsage(ct.Usage)
		if err != nil {
			return 0, 0, err
		}
		cpu += c
		mem += m
	}
	return cpu, mem, nil
}

// parseUsage convertit une consommation brute en millicores CPU et en octets mémoire.
func parseUsage(u usageJSON) (float64, float64, error) {
	cores, err := parseQuantity(u.CPU)
	if err != nil {
		return 0, 0, err
	}
	mem, err := parseQuantity(u.Memory)
	if err != nil {
		return 0, 0, err
	}
	return cores * 1000, mem, nil
}

// parseQuantity lit une quantité Kubernetes (ex. "250m", "1Gi") en flottant.
// Pourquoi approximatif : les nanocores de metrics-server dépassent la précision entière utile pour un tracé.
func parseQuantity(s string) (float64, error) {
	q, err := resource.ParseQuantity(s)
	if err != nil {
		return 0, err
	}
	return q.AsApproximateFloat64(), nil
}

// appName donne le nom d'application d'un pod : label standard, sinon propriétaire, sinon nom du pod.
// Pourquoi retirer le hash : un pod de Deployment a pour propriétaire un ReplicaSet « api-7d9f8c » ; on veut « api ».
func appName(p corev1.Pod) string {
	if v := p.Labels[appLabel]; v != "" {
		return v
	}
	if len(p.OwnerReferences) > 0 {
		owner := p.OwnerReferences[0]
		if hash := p.Labels[podHashLabel]; owner.Kind == "ReplicaSet" && hash != "" {
			return strings.TrimSuffix(owner.Name, "-"+hash)
		}
		if owner.Name != "" {
			return owner.Name
		}
	}
	return p.Name
}
