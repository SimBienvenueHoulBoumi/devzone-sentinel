package api

import (
	"errors"
	"net/http"
	"net/url"
	"time"

	"github.com/SimBienvenueHoulBoumi/devzone-sentinel/internal/metrics"
)

// metricsParams groups the validated parameters of /api/metrics.
type metricsParams struct {
	metric string
	scope  string
	unit   string
	name   string
	rng    time.Duration
	step   time.Duration
}

// metricsResponse is the response of /api/metrics; the unit is that of the series values.
type metricsResponse struct {
	Metric string             `json:"metric"`
	Unit   string             `json:"unit"`
	Series []metricsSeriesRow `json:"series"`
}

// metricsSeriesRow is a series: its labels and points [unix, value].
type metricsSeriesRow struct {
	Labels map[string]string `json:"labels"`
	Points [][2]float64      `json:"points"`
}

// handleMetrics serves metric series, restricted to superadmin like /api/apps.
// Why check permissions first: a caller without rights must not learn whether the parameters are valid.
func (h *Handler) handleMetrics(w http.ResponseWriter, r *http.Request) {
	groups := h.groups(r)
	if !groups["superadmin"] {
		writeError(w, http.StatusForbidden, "forbidden")
		return
	}
	params, err := parseMetricsParams(r.URL.Query())
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_request")
		return
	}

	sc, ok := h.scopeOf(w, r, false)
	if !ok {
		return
	}
	now := h.Now()
	series := []metrics.Series{}
	if sc.metrics != nil {
		series = sc.metrics.Query(metrics.Query{
			Metric: params.metric,
			Scope:  params.scope,
			Unit:   params.unit,
			Name:   params.name,
			From:   now.Add(-params.rng),
			To:     now,
			Step:   params.step,
		})
	}

	out := metricsResponse{Metric: params.metric, Unit: params.unit, Series: make([]metricsSeriesRow, 0, len(series))}
	for _, s := range series {
		pts := make([][2]float64, 0, len(s.Points))
		for _, p := range s.Points {
			pts = append(pts, [2]float64{float64(p.Time.Unix()), p.Value})
		}
		out.Series = append(out.Series, metricsSeriesRow{
			Labels: map[string]string{"scope": s.Key.Scope, "name": s.Key.Name},
			Points: pts,
		})
	}
	writeJSON(w, http.StatusOK, out)
}

// parseMetricsParams validates the parameters of /api/metrics; any out-of-bounds value is rejected (400).
// Why reject instead of correcting: a silently raised step would skew the displayed curve without anyone noticing.
func parseMetricsParams(q url.Values) (metricsParams, error) {
	var p metricsParams

	p.metric = q.Get("metric")
	if p.metric != metrics.MetricCPU && p.metric != metrics.MetricMemory && p.metric != metrics.MetricMemoryRequest &&
		p.metric != metrics.MetricMemoryRecommended {
		return p, errBadParam
	}
	p.scope = q.Get("scope")
	if p.scope != metrics.ScopeNode && p.scope != metrics.ScopeNamespace && p.scope != metrics.ScopeApp {
		return p, errBadParam
	}
	// Mémoire déclarée et recommandée appartiennent aux charges : pas de série par nœud.
	if (p.metric == metrics.MetricMemoryRequest || p.metric == metrics.MetricMemoryRecommended) && p.scope == metrics.ScopeNode {
		return p, errBadParam
	}
	p.unit = metrics.UnitFor(p.metric, p.scope)
	p.name = q.Get("name")

	p.rng = metrics.DefaultRange
	if v := q.Get("range"); v != "" {
		d, err := time.ParseDuration(v)
		if err != nil || d <= 0 || d > metrics.MaxRange {
			return p, errBadParam
		}
		p.rng = d
	}

	p.step = metrics.DefaultStep
	if v := q.Get("step"); v != "" {
		d, err := time.ParseDuration(v)
		if err != nil || d < metrics.MinStep {
			return p, errBadParam
		}
		p.step = d
	}
	return p, nil
}

// errBadParam reports an invalid query parameter; details are not exposed to the client.
var errBadParam = errors.New("invalid parameter")
