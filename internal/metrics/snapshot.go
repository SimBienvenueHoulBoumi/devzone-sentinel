package metrics

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"time"
)

// snapshotVersion est la version du format d'instantané. Une version inconnue est refusée au chargement.
const snapshotVersion = 1

// snapshotFileName est le nom fixe du fichier d'instantané dans METRICS_DIR.
const snapshotFileName = "metrics.json"

// SnapshotEvery est la période d'écriture de l'instantané, en plus de celle faite à l'arrêt.
const SnapshotEvery = 5 * time.Minute

// snapshotFile est le format JSON versionné de l'instantané.
type snapshotFile struct {
	Version int              `json:"version"`
	SavedAt time.Time        `json:"savedAt"`
	Series  []snapshotSeries `json:"series"`
}

// snapshotSeries est une série dans l'instantané.
type snapshotSeries struct {
	Metric string          `json:"metric"`
	Scope  string          `json:"scope"`
	Name   string          `json:"name"`
	Unit   string          `json:"unit"`
	Points []snapshotPoint `json:"points"`
}

// snapshotPoint est un point dans l'instantané, horodaté en secondes Unix.
type snapshotPoint struct {
	T int64   `json:"t"`
	V float64 `json:"v"`
}

// Persister sauvegarde et recharge le magasin dans un répertoire.
// Un dir vide désactive la persistance : les courbes sont alors perdues au redémarrage.
type Persister struct {
	dir    string
	store  *Store
	logger *slog.Logger
}

// NewPersister crée un persisteur. Un logger nil utilise le logger par défaut de slog.
func NewPersister(dir string, store *Store, logger *slog.Logger) *Persister {
	if logger == nil {
		logger = slog.Default()
	}
	return &Persister{dir: dir, store: store, logger: logger}
}

// Enabled indique si la persistance est active, c.-à-d. si METRICS_DIR est renseigné.
func (p *Persister) Enabled() bool {
	return p.dir != ""
}

// Load recharge l'instantané s'il existe. Une absence de fichier n'est pas une erreur (premier démarrage).
// now sert à écarter les points hors de la fenêtre de rétention.
func (p *Persister) Load(now time.Time) error {
	if !p.Enabled() {
		return nil
	}
	raw, err := os.ReadFile(p.path())
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("lecture de l'instantané : %w", err)
	}

	var f snapshotFile
	if err := json.Unmarshal(raw, &f); err != nil {
		return fmt.Errorf("décodage de l'instantané : %w", err)
	}
	if f.Version != snapshotVersion {
		return fmt.Errorf("version d'instantané %d non prise en charge", f.Version)
	}

	data := make([]SeriesData, 0, len(f.Series))
	for _, s := range f.Series {
		pts := make([]Point, 0, len(s.Points))
		for _, pt := range s.Points {
			pts = append(pts, Point{Time: time.Unix(pt.T, 0).UTC(), Value: pt.V})
		}
		data = append(data, SeriesData{
			Key:    SeriesKey{Metric: s.Metric, Scope: s.Scope, Name: s.Name, Unit: s.Unit},
			Points: pts,
		})
	}
	p.store.Import(data, now)
	p.logger.Info("métriques rechargées", "series", len(data), "savedAt", f.SavedAt)
	return nil
}

// Save écrit l'instantané de façon atomique : fichier temporaire, puis renommage.
// Pourquoi atomique : un arrêt brutal pendant l'écriture ne doit jamais laisser un JSON tronqué que le rechargement refuserait.
func (p *Persister) Save() error {
	if !p.Enabled() {
		return nil
	}
	if err := os.MkdirAll(p.dir, 0o755); err != nil {
		return fmt.Errorf("création du répertoire de métriques : %w", err)
	}

	f := snapshotFile{Version: snapshotVersion, SavedAt: time.Now().UTC()}
	for _, d := range p.store.Export() {
		s := snapshotSeries{
			Metric: d.Key.Metric,
			Scope:  d.Key.Scope,
			Name:   d.Key.Name,
			Unit:   d.Key.Unit,
			Points: make([]snapshotPoint, 0, len(d.Points)),
		}
		for _, pt := range d.Points {
			s.Points = append(s.Points, snapshotPoint{T: pt.Time.Unix(), V: pt.Value})
		}
		f.Series = append(f.Series, s)
	}
	buf, err := json.Marshal(f)
	if err != nil {
		return fmt.Errorf("encodage de l'instantané : %w", err)
	}

	tmp, err := os.CreateTemp(p.dir, snapshotFileName+".*.tmp")
	if err != nil {
		return fmt.Errorf("fichier temporaire d'instantané : %w", err)
	}
	tmpName := tmp.Name()
	// Tant que le renommage n'a pas réussi, le temporaire ne doit pas rester sur le volume.
	if err := writeAndSync(tmp, buf); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	if err := os.Rename(tmpName, p.path()); err != nil {
		_ = os.Remove(tmpName)
		return fmt.Errorf("renommage de l'instantané : %w", err)
	}
	return nil
}

// Run sauvegarde toutes les SnapshotEvery jusqu'à l'annulation de ctx.
// L'écriture finale à l'arrêt est faite par l'appelant, après l'arrêt du serveur HTTP.
func (p *Persister) Run(ctx context.Context) {
	if !p.Enabled() {
		return
	}
	ticker := time.NewTicker(SnapshotEvery)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if err := p.Save(); err != nil {
				p.logger.Error("sauvegarde des métriques impossible", "err", err)
			}
		}
	}
}

// path renvoie le chemin complet du fichier d'instantané.
func (p *Persister) path() string {
	return filepath.Join(p.dir, snapshotFileName)
}

// writeAndSync écrit le contenu, force la mise sur disque puis ferme le fichier.
// Pourquoi sync : sans fsync, le renommage peut survivre à une coupure alors que les données non.
func writeAndSync(f *os.File, buf []byte) error {
	if _, err := f.Write(buf); err != nil {
		_ = f.Close()
		return fmt.Errorf("écriture de l'instantané : %w", err)
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return fmt.Errorf("synchronisation de l'instantané : %w", err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("fermeture de l'instantané : %w", err)
	}
	return nil
}
