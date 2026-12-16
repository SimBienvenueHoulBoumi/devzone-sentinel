package events

import (
	"strconv"
	"sync"
	"time"
)

// DefaultCapacity est le nombre d'événements gardés en mémoire (et persistés).
const DefaultCapacity = 1000

// subscriberBuffer est la taille de la file de chaque abonné.
// Pourquoi une file : un abonné qui lit un peu moins vite que la cadence ne doit pas être coupé au premier à-coup.
const subscriberBuffer = 64

// subscriber est un abonné : un canal borné que le bus alimente sans jamais bloquer.
type subscriber struct {
	ch chan Event
}

// Bus garde les derniers événements dans un anneau et les diffuse aux abonnés.
// Le verrou protège à la fois l'anneau et la liste des abonnés, ce qui rend le replay sans trou possible.
type Bus struct {
	mu       sync.Mutex
	capacity int
	now      func() time.Time
	// nextSeq est le numéro du prochain événement ; il sert d'identifiant et reste croissant après un redémarrage.
	nextSeq uint64
	// ring est dans l'ordre chronologique : le plus ancien en tête.
	ring []Event
	subs map[*subscriber]struct{}
}

// NewBus crée un bus gardant capacity événements. now sert à horodater les événements sans date.
func NewBus(capacity int, now func() time.Time) *Bus {
	if capacity < 1 {
		capacity = DefaultCapacity
	}
	if now == nil {
		now = time.Now
	}
	return &Bus{capacity: capacity, now: now, subs: map[*subscriber]struct{}{}}
}

// Publish enregistre un événement, lui attribue un identifiant, puis le diffuse aux abonnés.
// Pourquoi une diffusion non bloquante : un abonné figé ne doit jamais retarder le producteur (watch, repair).
func (b *Bus) Publish(e Event) Event {
	b.mu.Lock()
	defer b.mu.Unlock()

	b.nextSeq++
	e.ID = strconv.FormatUint(b.nextSeq, 10)
	if e.Time.IsZero() {
		e.Time = b.now()
	}
	// Pourquoi tronquer à la seconde : toutes les routes de l'API servent une date RFC 3339 sans fraction.
	e.Time = e.Time.UTC().Truncate(time.Second)
	b.appendLocked(e)

	for sub := range b.subs {
		select {
		case sub.ch <- e:
		default:
			// Abonné trop lent : on le coupe. Son flux se termine et le client se reconnectera
			// avec Last-Event-ID pour combler ce qu'il a manqué.
			close(sub.ch)
			delete(b.subs, sub)
		}
	}
	return e
}

// Recent renvoie les limit derniers événements, du plus récent au plus ancien.
// Pourquoi une copie : l'appelant peut sérialiser sans tenir le verrou.
func (b *Bus) Recent(limit int) []Event {
	b.mu.Lock()
	defer b.mu.Unlock()

	n := len(b.ring)
	if limit < n {
		n = limit
	}
	out := make([]Event, 0, n)
	for i := len(b.ring) - 1; i >= len(b.ring)-n; i-- {
		out = append(out, b.ring[i])
	}
	return out
}

// SubscribeFrom inscrit un abonné et renvoie les événements postérieurs à lastID présents dans l'anneau.
// Pourquoi le replay et l'inscription sous le même verrou : aucun événement ne peut tomber entre les deux.
// lastID vide ou illisible signifie « pas de reprise » : seuls les événements à venir sont envoyés.
// cancel détache l'abonné ; il doit être appelé à la fin du flux, sinon le bus garderait le canal.
func (b *Bus) SubscribeFrom(lastID string) (replay []Event, ch <-chan Event, cancel func()) {
	b.mu.Lock()
	defer b.mu.Unlock()

	replay = []Event{}
	if after, ok := parseSeq(lastID); ok {
		for _, e := range b.ring {
			if seq, ok := parseSeq(e.ID); ok && seq > after {
				replay = append(replay, e)
			}
		}
	}

	sub := &subscriber{ch: make(chan Event, subscriberBuffer)}
	b.subs[sub] = struct{}{}

	cancel = func() {
		b.mu.Lock()
		defer b.mu.Unlock()
		// La présence dans la carte garantit qu'on ne ferme jamais deux fois le même canal
		// (le bus peut déjà l'avoir fermé s'il était trop lent).
		if _, ok := b.subs[sub]; ok {
			delete(b.subs, sub)
			close(sub.ch)
		}
	}
	return replay, sub.ch, cancel
}

// SubscriberCount renvoie le nombre d'abonnés actifs. Sert aux tests de déconnexion propre.
func (b *Bus) SubscriberCount() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return len(b.subs)
}

// Snapshot renvoie une copie de l'anneau, du plus ancien au plus récent, pour la persistance.
func (b *Bus) Snapshot() []Event {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := make([]Event, len(b.ring))
	copy(out, b.ring)
	return out
}

// Restore recharge des événements persistés et reprend la numérotation après le plus grand identifiant.
// Pourquoi reprendre la numérotation : un identifiant réutilisé ferait croire à un client déjà servi qu'il manque des événements.
func (b *Bus) Restore(evs []Event) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, e := range evs {
		if seq, ok := parseSeq(e.ID); ok && seq > b.nextSeq {
			b.nextSeq = seq
		}
		b.appendLocked(e)
	}
}

// appendLocked ajoute un événement en bout d'anneau et retire le plus ancien si la capacité est atteinte.
// Pourquoi décaler le tableau : il reste ainsi borné en taille, sans grossir à chaque ajout.
// L'appelant doit tenir b.mu.
func (b *Bus) appendLocked(e Event) {
	if len(b.ring) == b.capacity {
		copy(b.ring, b.ring[1:])
		b.ring = b.ring[:len(b.ring)-1]
	}
	b.ring = append(b.ring, e)
}

// parseSeq lit un identifiant d'événement. Un identifiant illisible est traité comme absent.
func parseSeq(id string) (uint64, bool) {
	if id == "" {
		return 0, false
	}
	seq, err := strconv.ParseUint(id, 10, 64)
	if err != nil {
		return 0, false
	}
	return seq, true
}
