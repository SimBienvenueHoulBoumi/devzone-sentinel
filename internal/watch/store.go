package watch

import (
	"sort"
	"sync"
)

// Store holds the latest state of watched applications in memory.
type Store struct {
	mu    sync.RWMutex
	items map[AppKey]AppState
}

// NewStore creates an empty Store.
func NewStore() *Store {
	return &Store{items: make(map[AppKey]AppState)}
}

// Update stores the state and reports whether it changed compared to the previous state.
func (s *Store) Update(state AppState) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	prev, ok := s.items[state.Key]
	s.items[state.Key] = state
	if !ok {
		return true
	}
	return !stateEqual(prev, state)
}

// Delete removes the state for a key and returns it.
// Pourquoi rendre l'état : l'appelant doit savoir si l'application supprimée était en erreur pour clore son alerte.
func (s *Store) Delete(key AppKey) (AppState, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	prev, ok := s.items[key]
	delete(s.items, key)
	return prev, ok
}

// Get returns the state for a key.
func (s *Store) Get(key AppKey) (AppState, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	v, ok := s.items[key]
	return v, ok
}

// Snapshot returns all states sorted by namespace then name, then kind.
func (s *Store) Snapshot() []AppState {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]AppState, 0, len(s.items))
	for _, v := range s.items {
		out = append(out, v)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Key.Namespace != out[j].Key.Namespace {
			return out[i].Key.Namespace < out[j].Key.Namespace
		}
		if out[i].Key.Name != out[j].Key.Name {
			return out[i].Key.Name < out[j].Key.Name
		}
		return out[i].Key.Kind < out[j].Key.Kind
	})
	return out
}

func stateEqual(a, b AppState) bool {
	if a.Key != b.Key || a.Healthy != b.Healthy || a.Reason != b.Reason || !a.Since.Equal(b.Since) {
		return false
	}
	if !stringMapEqual(a.Labels, b.Labels) || !stringMapEqual(a.Annotations, b.Annotations) || !stringMapEqual(a.PodLabels, b.PodLabels) {
		return false
	}
	return true
}

func stringMapEqual(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if b[k] != v {
			return false
		}
	}
	return true
}
