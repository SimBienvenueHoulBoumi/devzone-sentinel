package api

import (
	"context"
	"log/slog"

	"github.com/SimBienvenueHoulBoumi/devzone-sentinel/internal/clusters"
)

// modules renvoie le catalogue des modules et ceux en place sur les clusters connectés. installed vaut nil tant
// qu'aucun agent connecté n'a rapporté son socle : « pas installé » ne se déduit pas d'un silence.
func (h *Handler) modules(ctx context.Context) (catalog []clusters.Module, installed map[string]bool) {
	catalog = (*clusters.Base)(nil).CatalogOrLegacy()
	if h.registry == nil {
		return catalog, nil
	}
	views, err := h.registry.List(ctx)
	if err != nil {
		slog.Warn("cluster registry read failed", "err", err)
		return catalog, nil
	}
	for _, v := range views {
		if v.Status != clusters.StatusConnected || v.Base == nil {
			continue
		}
		if installed == nil {
			catalog, installed = v.Base.CatalogOrLegacy(), map[string]bool{}
		}
		for _, m := range v.Base.Modules {
			installed[m.Name] = true
		}
	}
	return catalog, installed
}
