package metrics

import (
	"sort"
	"sync"
	"time"
)

// ring est un tampon circulaire de points : quand il est plein, le point le plus ancien est écrasé.
// Pourquoi un tampon : la mémoire par série reste bornée par la fenêtre de rétention, sans nettoyage périodique.
type ring struct {
	buf      []Point
	head     int
	capacity int
}

// newRing crée un tampon de capacité donnée, au moins 1.
// Pourquoi le plancher à 1 : une capacité nulle ferait une division par zéro à l'écrasement.
func newRing(capacity int) *ring {
	if capacity < 1 {
		capacity = 1
	}
	// Le tampon grandit avec les points : une série brève (un Job) ne réserve pas 24 h d'avance.
	return &ring{capacity: capacity}
}

// push ajoute un point et écrase le plus ancien si le tampon est plein.
// Pourquoi head : il pointe sur le plus ancien point une fois le tampon plein.
func (r *ring) push(p Point) {
	if len(r.buf) < r.capacity {
		r.buf = append(r.buf, p)
		return
	}
	r.buf[r.head] = p
	r.head = (r.head + 1) % r.capacity
}

// points renvoie une copie des points du plus ancien au plus récent.
// Pourquoi une copie : l'appelant peut relâcher le verrou du magasin sans risque de course.
func (r *ring) points() []Point {
	out := make([]Point, 0, len(r.buf))
	out = append(out, r.buf[r.head:]...)
	out = append(out, r.buf[:r.head]...)
	return out
}

// Store garde une série par clé, chacune bornée par la fenêtre de rétention.
// Il est partagé entre le collecteur (écriture) et l'API (lecture) : d'où le verrou.
type Store struct {
	mu        sync.RWMutex
	retention time.Duration
	capacity  int
	series    map[SeriesKey]*ring
	// pruned : dernier ménage des séries éteintes.
	pruned time.Time
}

// pruneEvery : période du ménage des séries dont plus aucun point n'est servi.
const pruneEvery = 10 * time.Minute

// pruneLocked retire les séries dont le dernier point a passé la rétention. Pourquoi : chaque Job, chaque application
// supprimée laisse une série ; gardées, elles feraient grossir la mémoire sans fin. L'appelant tient le verrou.
func (s *Store) pruneLocked(now time.Time) {
	if s.retention <= 0 || now.Sub(s.pruned) < pruneEvery {
		return
	}
	s.pruned = now
	cutoff := now.Add(-s.retention)
	for key, r := range s.series {
		if last, ok := r.last(); !ok || last.Before(cutoff) {
			delete(s.series, key)
		}
	}
}

// last renvoie la date du point le plus récent.
func (r *ring) last() (time.Time, bool) {
	if len(r.buf) == 0 {
		return time.Time{}, false
	}
	return r.buf[(r.head+len(r.buf)-1)%len(r.buf)].Time, true
}

// NewStore crée un magasin. La capacité de chaque tampon couvre la rétention à la cadence de collecte.
func NewStore(retention, interval time.Duration) *Store {
	capacity := 1
	if interval > 0 && retention > 0 {
		capacity = int(retention/interval) + 1
	}
	return &Store{retention: retention, capacity: capacity, series: map[SeriesKey]*ring{}}
}

// Append ajoute un échantillon à la série donnée, en la créant si besoin.
func (s *Store) Append(key SeriesKey, at time.Time, value float64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pruneLocked(at)
	r, ok := s.series[key]
	if !ok {
		r = newRing(s.capacity)
		s.series[key] = r
	}
	r.push(Point{Time: at, Value: value})
}

// Query renvoie les séries correspondant à la requête, avec leurs points dans [From, To].
// Pourquoi trier par nom : la réponse doit être stable d'un appel à l'autre pour le tracé côté client.
func (s *Store) Query(q Query) []Series {
	s.mu.RLock()
	defer s.mu.RUnlock()

	keys := make([]SeriesKey, 0)
	for key := range s.series {
		if key.Metric != q.Metric || key.Scope != q.Scope || key.Unit != q.Unit {
			continue
		}
		if q.Name != "" && key.Name != q.Name {
			continue
		}
		keys = append(keys, key)
	}
	sort.Slice(keys, func(i, j int) bool { return keys[i].Name < keys[j].Name })

	out := []Series{}
	for _, key := range keys {
		var pts []Point
		for _, p := range s.series[key].points() {
			if p.Time.Before(q.From) || p.Time.After(q.To) {
				continue
			}
			pts = append(pts, p)
		}
		// Une série sans point dans la fenêtre n'apporte rien au tracé : on l'omet.
		if len(pts) == 0 {
			continue
		}
		out = append(out, Series{Key: key, Points: resample(pts, q.Step)})
	}
	return out
}

// resample regroupe les points par tranches de step, alignées sur l'epoch, et prend leur moyenne.
// Pourquoi la moyenne : une courbe de 24 h à 30 s compte 2 880 points ; la moyenne réduit la réponse sans perdre la tendance.
func resample(pts []Point, step time.Duration) []Point {
	if step <= 0 {
		return pts
	}
	stepSec := int64(step / time.Second)
	if stepSec < 1 {
		stepSec = 1
	}

	type acc struct {
		sum float64
		n   int
	}
	buckets := map[int64]*acc{}
	for _, p := range pts {
		b := p.Time.Unix() / stepSec * stepSec
		a := buckets[b]
		if a == nil {
			a = &acc{}
			buckets[b] = a
		}
		a.sum += p.Value
		a.n++
	}

	starts := make([]int64, 0, len(buckets))
	for b := range buckets {
		starts = append(starts, b)
	}
	sort.Slice(starts, func(i, j int) bool { return starts[i] < starts[j] })

	out := make([]Point, 0, len(starts))
	for _, b := range starts {
		a := buckets[b]
		out = append(out, Point{Time: time.Unix(b, 0).UTC(), Value: a.sum / float64(a.n)})
	}
	return out
}

// SeriesData est une série complète, telle qu'elle est persistée dans l'instantané.
type SeriesData struct {
	Key    SeriesKey
	Points []Point
}

// Export copie toutes les séries pour l'instantané.
// Pourquoi une copie : l'écriture disque se fait hors verrou et ne bloque pas la collecte.
func (s *Store) Export() []SeriesData {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]SeriesData, 0, len(s.series))
	for key, r := range s.series {
		out = append(out, SeriesData{Key: key, Points: r.points()})
	}
	return out
}

// Import recharge des séries sauvegardées. Les points plus anciens que la rétention, par rapport à now, sont ignorés.
// Pourquoi filtrer ici : un instantané vieux de plusieurs jours ne doit pas ressusciter des courbes périmées.
func (s *Store) Import(data []SeriesData, now time.Time) {
	cutoff := now.Add(-s.retention)
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, d := range data {
		r, ok := s.series[d.Key]
		if !ok {
			r = newRing(s.capacity)
			s.series[d.Key] = r
		}
		for _, p := range d.Points {
			if p.Time.Before(cutoff) {
				continue
			}
			r.push(p)
		}
	}
}
