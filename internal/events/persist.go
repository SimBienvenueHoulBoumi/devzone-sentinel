package events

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

// eventsSnapshotVersion est la version du format d'instantané. Une version inconnue est refusée au chargement.
const eventsSnapshotVersion = 1

// eventsFileName est le nom fixe du fichier dans METRICS_DIR, à côté de metrics.json.
const eventsFileName = "events.json"

// EventsSnapshotEvery est la période d'écriture de l'instantané, en plus de celle faite à l'arrêt.
const EventsSnapshotEvery = 5 * time.Minute

// eventsFile est le format JSON versionné de l'instantané.
type eventsFile struct {
	Version int       `json:"version"`
	SavedAt time.Time `json:"savedAt"`
	Events  []Event   `json:"events"`
}

// Persister sauvegarde et recharge le bus dans un répertoire.
// Un dir vide désactive la persistance : les événements sont alors perdus au redémarrage.
type Persister struct {
	dir    string
	bus    *Bus
	logger *slog.Logger
}

// NewPersister crée un persisteur. Un logger nil utilise le logger par défaut de slog.
func NewPersister(dir string, bus *Bus, logger *slog.Logger) *Persister {
	if logger == nil {
		logger = slog.Default()
	}
	return &Persister{dir: dir, bus: bus, logger: logger}
}

// Enabled indique si la persistance est active, c.-à-d. si METRICS_DIR est renseigné.
func (p *Persister) Enabled() bool {
	return p.dir != ""
}

// Load recharge l'instantané s'il existe. Une absence de fichier n'est pas une erreur (premier démarrage).
// Pourquoi pas de filtrage par date : la borne est la capacité de l'anneau, pas une fenêtre temporelle.
func (p *Persister) Load() error {
	if !p.Enabled() {
		return nil
	}
	raw, err := os.ReadFile(p.path())
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("lecture de l'instantané d'événements : %w", err)
	}

	var f eventsFile
	if err := json.Unmarshal(raw, &f); err != nil {
		return fmt.Errorf("décodage de l'instantané d'événements : %w", err)
	}
	if f.Version != eventsSnapshotVersion {
		return fmt.Errorf("version d'instantané d'événements %d non prise en charge", f.Version)
	}
	p.bus.Restore(f.Events)
	p.logger.Info("événements rechargés", "events", len(f.Events), "savedAt", f.SavedAt)
	return nil
}

// Save écrit l'instantané de façon atomique : fichier temporaire, puis renommage.
// Pourquoi atomique : un arrêt brutal pendant l'écriture ne doit jamais laisser un JSON tronqué que le rechargement refuserait.
func (p *Persister) Save() error {
	if !p.Enabled() {
		return nil
	}
	if err := os.MkdirAll(p.dir, 0o755); err != nil {
		return fmt.Errorf("création du répertoire d'événements : %w", err)
	}

	buf, err := json.Marshal(eventsFile{
		Version: eventsSnapshotVersion,
		SavedAt: time.Now().UTC(),
		Events:  p.bus.Snapshot(),
	})
	if err != nil {
		return fmt.Errorf("encodage de l'instantané d'événements : %w", err)
	}

	tmp, err := os.CreateTemp(p.dir, eventsFileName+".*.tmp")
	if err != nil {
		return fmt.Errorf("fichier temporaire d'événements : %w", err)
	}
	tmpName := tmp.Name()
	// Tant que le renommage n'a pas réussi, le temporaire ne doit pas rester sur le volume.
	if err := writeAndSync(tmp, buf); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	if err := os.Rename(tmpName, p.path()); err != nil {
		_ = os.Remove(tmpName)
		return fmt.Errorf("renommage de l'instantané d'événements : %w", err)
	}
	return nil
}

// Run sauvegarde toutes les EventsSnapshotEvery jusqu'à l'annulation de ctx.
// L'écriture finale à l'arrêt est faite par l'appelant, après l'arrêt du serveur HTTP.
func (p *Persister) Run(ctx context.Context) {
	if !p.Enabled() {
		return
	}
	ticker := time.NewTicker(EventsSnapshotEvery)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if err := p.Save(); err != nil {
				p.logger.Error("sauvegarde des événements impossible", "err", err)
			}
		}
	}
}

// path renvoie le chemin complet du fichier d'instantané.
func (p *Persister) path() string {
	return filepath.Join(p.dir, eventsFileName)
}

// writeAndSync écrit le contenu, force la mise sur disque puis ferme le fichier.
// Pourquoi sync : sans fsync, le renommage peut survivre à une coupure alors que les données non.
// Pourquoi dupliqué de metrics : le paquet metrics reste inchangé ; la logique est triviale.
func writeAndSync(f *os.File, buf []byte) error {
	if _, err := f.Write(buf); err != nil {
		_ = f.Close()
		return fmt.Errorf("écriture de l'instantané d'événements : %w", err)
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return fmt.Errorf("synchronisation de l'instantané d'événements : %w", err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("fermeture de l'instantané d'événements : %w", err)
	}
	return nil
}
