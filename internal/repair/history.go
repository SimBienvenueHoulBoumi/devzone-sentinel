package repair

import (
	"sync"
	"time"

	"github.com/SimBienvenueHoulBoumi/devzone-sentinel/internal/watch"
)

// Entry records one repair decision/action.
type Entry struct {
	Time   time.Time
	Key    watch.AppKey
	Action Action
	Reason string
	Result string
	DryRun bool
	// Author : AuthorAutomatic, ou le membre qui a accepté l'action.
	Author string
	// id relie l'entrée à une tentative, pour y écrire son résultat vérifié.
	id string
}

// AuthorAutomatic est l'auteur d'une action décidée par la sentinelle.
const AuthorAutomatic = "automatic"

// History is a fixed-size in-memory ring buffer of entries.
type History struct {
	mu      sync.RWMutex
	entries []Entry
	max     int
}

// NewHistory creates a History with the given capacity.
func NewHistory(max int) *History {
	if max <= 0 {
		max = 500
	}
	return &History{max: max}
}

// Add appends an entry, evicting the oldest when full.
func (h *History) Add(e Entry) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.entries = append(h.entries, e)
	if len(h.entries) > h.max {
		h.entries = h.entries[len(h.entries)-h.max:]
	}
}

// CountSince returns the number of effective (non-dry-run) repairs for key since t.
func (h *History) CountSince(key watch.AppKey, since time.Time) int {
	h.mu.RLock()
	defer h.mu.RUnlock()
	n := 0
	for _, e := range h.entries {
		if e.Key == key && e.Action != ActionGiveUp && !e.DryRun && !e.Time.Before(since) {
			n++
		}
	}
	return n
}

// HasGiveUpSince reports whether a GiveUp was recorded for key since t.
func (h *History) HasGiveUpSince(key watch.AppKey, since time.Time) bool {
	h.mu.RLock()
	defer h.mu.RUnlock()
	for _, e := range h.entries {
		if e.Key == key && e.Action == ActionGiveUp && !e.Time.Before(since) {
			return true
		}
	}
	return false
}

// setResult écrit le résultat vérifié d'une tentative.
func (h *History) setResult(id, result string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for i := range h.entries {
		if id != "" && h.entries[i].id == id {
			h.entries[i].Result = result
		}
	}
}

// Entries returns a copy of entries, most recent first.
func (h *History) Entries() []Entry {
	h.mu.RLock()
	defer h.mu.RUnlock()
	out := make([]Entry, len(h.entries))
	copy(out, h.entries)
	for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
		out[i], out[j] = out[j], out[i]
	}
	return out
}

// Prune removes entries older than retention and returns how many were removed. A zero retention keeps everything.
// Pourquoi le même délai que l'activité : une réparation ancienne n'aide plus à comprendre l'état actuel.
func (h *History) Prune(retention time.Duration, now time.Time) int {
	if retention <= 0 {
		return 0
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	kept := h.entries[:0]
	for _, e := range h.entries {
		if now.Sub(e.Time) <= retention {
			kept = append(kept, e)
		}
	}
	removed := len(h.entries) - len(kept)
	h.entries = kept
	return removed
}
