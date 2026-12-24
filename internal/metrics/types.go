package metrics

import "time"

// Métriques suivies : CPU et mémoire consommés, et mémoire déclarée (requests des pods en marche).
// Pourquoi la mémoire déclarée : c'est ce que l'ordonnanceur voit ; l'écart avec l'usage est la mémoire non réservée.
const (
	MetricCPU           = "cpu"
	MetricMemory        = "memory"
	MetricMemoryRequest = "memory_request"
	// MetricMemoryRecommended : mémoire cible recommandée par le VPA (recommandation seulement, rien n'est modifié).
	MetricMemoryRecommended = "memory_recommended"
)

// Portées d'une série : un nœud, un namespace ou une application.
const (
	ScopeNode      = "node"
	ScopeNamespace = "namespace"
	ScopeApp       = "app"
)

// Unités des valeurs stockées. Les nœuds ont deux séries : le pourcentage de l'allouable
// (exposé par l'API) et la valeur brute (conservée pour les usages futurs).
const (
	UnitPercent    = "percent"
	UnitMillicores = "millicores"
	UnitBytes      = "bytes"
)

// Bornes et valeurs par défaut des requêtes et de la collecte.
const (
	// DefaultInterval est la cadence de collecte si rien n'est configuré.
	DefaultInterval = 30 * time.Second
	// DefaultRange est la fenêtre affichée quand le client n'en demande pas.
	DefaultRange = time.Hour
	// MaxRange borne la fenêtre d'une requête : au-delà, la réponse deviendrait trop lourde.
	MaxRange = 24 * time.Hour
	// DefaultStep est le pas de rééchantillonnage par défaut.
	DefaultStep = 30 * time.Second
	// MinStep empêche de demander plus de points que la cadence de collecte ne peut en fournir.
	MinStep = 30 * time.Second
)

// SeriesKey identifie une série. L'unité fait partie de la clé pour qu'un même nœud
// puisse être stocké en pourcentage et en valeur brute sans collision.
type SeriesKey struct {
	Metric string
	Scope  string
	Name   string
	Unit   string
}

// Point est un échantillon horodaté.
type Point struct {
	Time  time.Time
	Value float64
}

// Series est une série renvoyée par une requête, déjà rééchantillonnée.
type Series struct {
	Key    SeriesKey
	Points []Point
}

// Query décrit une requête sur le magasin.
// Name vide signifie toutes les séries ; Step <= 0 renvoie les points bruts.
type Query struct {
	Metric string
	Scope  string
	Unit   string
	Name   string
	From   time.Time
	To     time.Time
	Step   time.Duration
}

// UnitFor renvoie l'unité exposée par l'API pour une métrique et une portée.
// Les nœuds sont rapportés à leur allouable (pourcentage) ; namespaces et applications en valeur brute.
func UnitFor(metric, scope string) string {
	if scope == ScopeNode {
		return UnitPercent
	}
	if metric == MetricMemory || metric == MetricMemoryRequest || metric == MetricMemoryRecommended {
		return UnitBytes
	}
	return UnitMillicores
}
