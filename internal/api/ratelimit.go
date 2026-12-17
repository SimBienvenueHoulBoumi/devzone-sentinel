package api

import (
	"math"
	"sync"
	"time"
)

// tokenBucket limite un débit : capacity jetons, rechargés régulièrement sur la durée per.
// Pourquoi un seau à jetons : il absorbe une courte rafale légitime tout en plafonnant le débit moyen.
type tokenBucket struct {
	mu       sync.Mutex
	capacity float64
	perSec   float64
	tokens   float64
	last     time.Time
	// now est injectable pour que les tests puissent avancer le temps sans attendre.
	now func() time.Time
}

// newTokenBucket crée un seau plein de capacity jetons, rechargé sur la durée per.
func newTokenBucket(capacity int, per time.Duration, now func() time.Time) *tokenBucket {
	return &tokenBucket{
		capacity: float64(capacity),
		perSec:   float64(capacity) / per.Seconds(),
		tokens:   float64(capacity),
		last:     now(),
		now:      now,
	}
}

// allow consomme un jeton s'il en reste un. Faux signifie que la requête doit être refusée (429).
// Pourquoi recharger avant de décider : le temps écoulé depuis le dernier appel doit compter, même si le seau était vide.
func (b *tokenBucket) allow() bool {
	b.mu.Lock()
	defer b.mu.Unlock()

	t := b.now()
	if t.After(b.last) {
		b.tokens = math.Min(b.capacity, b.tokens+t.Sub(b.last).Seconds()*b.perSec)
		b.last = t
	}
	if b.tokens < 1 {
		return false
	}
	b.tokens--
	return true
}

// ipLimiter applique un seau à jetons par clé (ici, l'adresse du client).
// Pourquoi un seau par adresse : un agent ou un inconnu ne doit pas pouvoir épuiser le débit des autres.
type ipLimiter struct {
	mu       sync.Mutex
	capacity int
	per      time.Duration
	now      func() time.Time
	buckets  map[string]*ipBucket
}

// ipBucket est le seau d'une adresse et l'instant de sa dernière requête, pour l'élaguer quand il devient inactif.
type ipBucket struct {
	bucket *tokenBucket
	seen   time.Time
}

// ipLimiterPruneAt est le nombre de seaux au-delà duquel les seaux inactifs sont retirés.
const ipLimiterPruneAt = 1024

// newIPLimiter crée un limiteur de capacity requêtes par période per, par clé.
func newIPLimiter(capacity int, per time.Duration, now func() time.Time) *ipLimiter {
	return &ipLimiter{capacity: capacity, per: per, now: now, buckets: map[string]*ipBucket{}}
}

// allow consomme un jeton pour la clé key. Faux signifie que la requête doit être refusée (429).
func (l *ipLimiter) allow(key string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()

	now := l.now()
	if len(l.buckets) >= ipLimiterPruneAt {
		// Un seau inactif depuis une période complète est plein : le retirer ne change aucune décision.
		for k, b := range l.buckets {
			if now.Sub(b.seen) >= l.per {
				delete(l.buckets, k)
			}
		}
	}
	b, ok := l.buckets[key]
	if !ok {
		b = &ipBucket{bucket: newTokenBucket(l.capacity, l.per, l.now)}
		l.buckets[key] = b
	}
	b.seen = now
	return b.bucket.allow()
}
