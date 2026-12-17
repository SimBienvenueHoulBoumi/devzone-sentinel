package settings

import (
	"sync"
	"time"
)

// Snapshot est une copie cohérente de l'état des réglages. Le jeton n'y figure pas : il s'obtient par Store.Token.
// TokenHost est l'hôte où le jeton a été saisi (jamais le jeton lui-même).
type Snapshot struct {
	Settings       Settings
	TokenPresent   bool
	TokenHost      string
	TokenExpiresAt *time.Time
}

// Store détient l'état effectif des réglages. Il est lu à chaque écriture GitLab et à chaque décision de réparation.
// Le jeton n'est gardé qu'en mémoire : il n'est jamais renvoyé par l'API ni journalisé.
type Store struct {
	mu        sync.RWMutex
	settings  Settings
	token     string
	tokenHost string
	expiresAt *time.Time
	subs      []func(Snapshot)
}

// NewStore crée le magasin avec les valeurs initiales.
func NewStore(initial Settings) *Store {
	return &Store{settings: initial}
}

// Snapshot renvoie l'état courant.
func (st *Store) Snapshot() Snapshot {
	st.mu.RLock()
	defer st.mu.RUnlock()
	return st.snapshotLocked()
}

// snapshotLocked suppose le verrou tenu.
func (st *Store) snapshotLocked() Snapshot {
	snap := Snapshot{Settings: st.settings, TokenPresent: st.token != "", TokenHost: st.tokenHost}
	if st.expiresAt != nil {
		t := *st.expiresAt
		snap.TokenExpiresAt = &t
	}
	return snap
}

// Token renvoie le jeton GitLab. Réservé aux clients qui écrivent dans GitLab : ne jamais le journaliser ni le renvoyer.
func (st *Store) Token() string {
	st.mu.RLock()
	defer st.mu.RUnlock()
	return st.token
}

// OnChange enregistre une fonction appelée après chaque changement effectif. À enregistrer avant le démarrage.
// Pourquoi : la bascule à chaud du réparateur doit suivre le magasin sans que celui-ci connaisse le réparateur.
func (st *Store) OnChange(fn func(Snapshot)) {
	st.mu.Lock()
	defer st.mu.Unlock()
	st.subs = append(st.subs, fn)
}

// SetSettings remplace les réglages non secrets. Les abonnés sont prévenus seulement si la valeur change.
func (st *Store) SetSettings(s Settings) {
	st.mu.Lock()
	changed := s != st.settings
	st.settings = s
	snap := st.snapshotLocked()
	subs := st.subs
	st.mu.Unlock()
	if changed {
		notify(subs, snap)
	}
}

// gitlabState renvoie, sous un seul verrou, les réglages, le jeton et son hôte d'enregistrement.
// Pourquoi d'un coup : la connexion GitLab ne doit jamais mélanger un jeton et l'hôte d'un autre état.
func (st *Store) gitlabState() (Settings, string, string) {
	st.mu.RLock()
	defer st.mu.RUnlock()
	return st.settings, st.token, st.tokenHost
}

// SetToken remplace le jeton et l'hôte où il a été saisi. Une nouvelle valeur efface la date d'expiration connue :
// elle ne vaut plus pour ce jeton. Un jeton vide efface aussi l'hôte.
func (st *Store) SetToken(token, host string) {
	st.mu.Lock()
	if token == "" {
		host = ""
	}
	changed := token != st.token || host != st.tokenHost
	if changed {
		st.token = token
		st.tokenHost = host
		st.expiresAt = nil
	}
	snap := st.snapshotLocked()
	subs := st.subs
	st.mu.Unlock()
	if changed {
		notify(subs, snap)
	}
}

// SetTokenExpiry enregistre la date d'expiration du jeton courant (nil si inconnue ou absente).
func (st *Store) SetTokenExpiry(t *time.Time) {
	st.mu.Lock()
	defer st.mu.Unlock()
	if t == nil {
		st.expiresAt = nil
		return
	}
	v := *t
	st.expiresAt = &v
}

// notify appelle les abonnés hors du verrou, pour qu'un abonné puisse relire le magasin sans blocage.
func notify(subs []func(Snapshot), snap Snapshot) {
	for _, fn := range subs {
		fn(snap)
	}
}
