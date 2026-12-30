package updates

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"sync"
	"time"
)

// DefaultURL : versions éprouvées ensemble, jointes à la dernière release publiée de devzone-agent.
const DefaultURL = "https://github.com/SimBienvenueHoulBoumi/devzone-agent/releases/latest/download/devzone-release.json"

const (
	checkEvery   = 24 * time.Hour
	retryAfter   = time.Hour
	checkTimeout = 30 * time.Second
	// maxRelease borne la réponse lue : le fichier tient en quelques dizaines d'octets.
	maxRelease = 4 << 10
)

// Online relit une fois par jour les versions publiées. Pourquoi : sans Ansible, rien d'autre ne les annonce.
// Il ne fait que les lire ; seul l'administrateur lance une mise à jour.
type Online struct {
	url    string
	client *http.Client
	logger *slog.Logger
	every  time.Duration
	retry  time.Duration

	mu     sync.RWMutex
	latest map[string]string
}

// NewOnline prépare la lecture de url.
func NewOnline(url string, logger *slog.Logger) *Online {
	return &Online{url: url, logger: logger, every: checkEvery, retry: retryAfter, client: &http.Client{
		Timeout: checkTimeout,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if req.URL.Scheme != "https" {
				return errors.New("redirect outside https refused")
			}
			if len(via) >= 5 {
				return errors.New("too many redirects")
			}
			return nil
		},
	}}
}

// Run lit les versions tout de suite, puis chaque jour ; après un échec, les dernières lues restent valables.
func (o *Online) Run(ctx context.Context) {
	for {
		wait := o.every
		if release, err := o.fetch(ctx); err != nil {
			wait = o.retry
			// Info : sans accès à Internet, c'est l'état normal, pas une panne.
			o.logger.Info("published versions not read", "err", err, "retry", wait)
		} else {
			o.mu.Lock()
			o.latest = release
			o.mu.Unlock()
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
	}
}

// Latest renvoie les dernières versions lues ; nil avant la première lecture réussie.
func (o *Online) Latest() map[string]string {
	o.mu.RLock()
	defer o.mu.RUnlock()
	return o.latest
}

func (o *Online) fetch(ctx context.Context) (map[string]string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, o.url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "devzone")
	res, err := o.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("published versions: %s", res.Status)
	}
	var got map[string]string
	if err := json.NewDecoder(io.LimitReader(res.Body, maxRelease)).Decode(&got); err != nil {
		return nil, fmt.Errorf("published versions: %w", err)
	}
	out := make(map[string]string, len(keys))
	for _, k := range keys {
		// Un jeu incomplet mélangerait des versions jamais essayées ensemble.
		if !versionPattern.MatchString(got[k]) {
			return nil, fmt.Errorf("published versions: no valid version for %s", k)
		}
		out[k] = got[k]
	}
	return out, nil
}

// newest choisit un jeu entier : celui publié, sauf si l'une de ses versions est plus ancienne que celle de
// l'installeur (publication pas encore visible, par exemple).
func newest(installer, published map[string]string) map[string]string {
	if published == nil {
		return installer
	}
	for _, k := range keys {
		if Newer(installer[k], published[k]) {
			return installer
		}
	}
	return published
}
