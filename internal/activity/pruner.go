// Package activity tient la page Activité à jour : il retire ce qui est résolu depuis plus que le délai réglé.
// Pourquoi un paquet à part : il touche à la fois aux événements et à l'historique des réparations,
// et repair importe déjà events.
package activity

import (
	"context"
	"log/slog"
	"time"

	"github.com/SimBienvenueHoulBoumi/devzone-sentinel/internal/events"
	"github.com/SimBienvenueHoulBoumi/devzone-sentinel/internal/repair"
)

// Pruner retire périodiquement les activités résolues du bus et de l'historique des réparations.
type Pruner struct {
	bus           *events.Bus
	history       *repair.History
	retentionDays func() int
	interval      time.Duration
	save          func() error
	logger        *slog.Logger
	now           func() time.Time
}

// NewPruner crée le ménage. retentionDays est relu à chaque passage : un changement de réglage s'applique
// sans redémarrage ; 0 désactive le ménage.
func NewPruner(bus *events.Bus, history *repair.History, retentionDays func() int, interval time.Duration,
	save func() error, logger *slog.Logger) *Pruner {
	return &Pruner{bus: bus, history: history, retentionDays: retentionDays, interval: interval,
		save: save, logger: logger, now: time.Now}
}

// Once fait un passage et renvoie le nombre d'événements retirés ; il sauvegarde seulement si quelque chose a changé.
func (p *Pruner) Once() int {
	days := p.retentionDays()
	if days <= 0 {
		return 0
	}
	retention := time.Duration(days) * 24 * time.Hour
	p.history.Prune(retention, p.now())
	n := p.bus.Prune(retention)
	if n == 0 {
		return 0
	}
	p.logger.Info("activité : événements résolus retirés", "nombre", n, "délai_jours", days)
	if err := p.save(); err != nil {
		p.logger.Warn("activité : sauvegarde après ménage impossible", "err", err)
	}
	return n
}

// Run fait un passage au démarrage, puis un à chaque intervalle, jusqu'à l'arrêt du contexte.
func (p *Pruner) Run(ctx context.Context) {
	p.Once()
	t := time.NewTicker(p.interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			p.Once()
		}
	}
}
