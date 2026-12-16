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
