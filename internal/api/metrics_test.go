package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/SimBienvenueHoulBoumi/devzone-sentinel/internal/metrics"
	"github.com/SimBienvenueHoulBoumi/devzone-sentinel/internal/repair"
	"github.com/SimBienvenueHoulBoumi/devzone-sentinel/internal/watch"
)

// metricsNow est l'instant fixe utilisé par les tests de métriques.
var metricsNow = time.Date(2026, 1, 1, 1, 0, 0, 0, time.UTC)

// newMetricsHandler crée un handler avec un magasin pré-rempli : un nœud, un namespace et une application.
func newMetricsHandler(t *testing.T) *Handler {
	t.Helper()
	store := metrics.NewStore(24*time.Hour, 30*time.Second)
	store.Append(metrics.SeriesKey{Metric: metrics.MetricCPU, Scope: metrics.ScopeNode, Name: "n1", Unit: metrics.UnitPercent}, metricsNow.Add(-10*time.Minute), 40)
	store.Append(metrics.SeriesKey{Metric: metrics.MetricCPU, Scope: metrics.ScopeNode, Name: "n1", Unit: metrics.UnitPercent}, metricsNow.Add(-9*time.Minute-30*time.Second), 50)
	store.Append(metrics.SeriesKey{Metric: metrics.MetricCPU, Scope: metrics.ScopeNamespace, Name: "shop", Unit: metrics.UnitMillicores}, metricsNow.Add(-5*time.Minute), 550)
	store.Append(metrics.SeriesKey{Metric: metrics.MetricMemory, Scope: metrics.ScopeNamespace, Name: "shop", Unit: metrics.UnitBytes}, metricsNow.Add(-5*time.Minute), 1024)
	store.Append(metrics.SeriesKey{Metric: metrics.MetricCPU, Scope: metrics.ScopeApp, Name: "shop/api", Unit: metrics.UnitMillicores}, metricsNow.Add(-5*time.Minute), 500)

	h := NewHandler(watch.NewStore(), repair.NewHistory(10), fakeLinks{}, "X-Groups").WithMetrics(store)
	h.Now = func() time.Time { return metricsNow }
	return h
}

// doMetrics exécute GET /api/metrics avec les groupes et la requête donnés.
func doMetrics(h *Handler, query, groups string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, "/api/metrics?"+query, nil)
	if groups != "" {
		req.Header.Set("X-Groups", groups)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestMetricsAccessMatrix(t *testing.T) {
	h := newMetricsHandler(t)
	query := "metric=cpu&scope=node"
	tests := []struct {
		name   string
		groups string
		want   int
	}{
		{name: "superadmin", groups: "superadmin", want: 200},
		{name: "superadmin parmi d'autres", groups: "portail, superadmin", want: 200},
		{name: "portail seul", groups: "portail", want: 403},
		{name: "autre groupe", groups: "other", want: 403},
		{name: "aucun groupe", groups: "", want: 403},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec := doMetrics(h, query, tt.groups)
			if rec.Code != tt.want {
				t.Fatalf("status=%d want %d body=%s", rec.Code, tt.want, rec.Body.String())
			}
			if tt.want == http.StatusForbidden {
				var body map[string]string
				if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || body["error"] != "forbidden" {
					t.Fatalf("corps 403 = %q, veut {\"error\":\"forbidden\"}", rec.Body.String())
				}
			}
		})
	}
}

func TestMetricsInvalidParams(t *testing.T) {
	h := newMetricsHandler(t)
	queries := []string{
		"",                                     // metric et scope requis
		"scope=node",                           // metric manquant
		"metric=disk&scope=node",               // métrique inconnue
		"metric=cpu",                           // scope manquant
		"metric=cpu&scope=pod",                 // portée inconnue
		"metric=cpu&scope=node&range=0s",       // fenêtre nulle
		"metric=cpu&scope=node&range=-1h",      // fenêtre négative
		"metric=cpu&scope=node&range=25h",      // au-delà du plafond de 24 h
		"metric=cpu&scope=node&range=abc",      // durée illisible
		"metric=cpu&scope=node&step=10s",       // pas sous le minimum de 30 s
		"metric=cpu&scope=node&step=abc",       // pas illisible
		"metric=memory&scope=app&step=-30s",    // pas négatif
		"metric=memory_request&scope=node",     // mémoire déclarée sans série par nœud
		"metric=memory_recommended&scope=node", // recommandation sans série par nœud
	}
	for _, q := range queries {
		t.Run(q, func(t *testing.T) {
			rec := doMetrics(h, q, "superadmin")
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("status=%d want 400 body=%s", rec.Code, rec.Body.String())
			}
			if ct := rec.Header().Get("Content-Type"); ct != "application/json; charset=utf-8" {
				t.Fatalf("content-type=%q", ct)
			}
			if got := strings.TrimSpace(rec.Body.String()); got != `{"error":"bad_request"}` {
				t.Fatalf("corps = %q, veut {\"error\":\"bad_request\"}", got)
			}
		})
	}
}

func TestMetricsBoundaryParamsAccepted(t *testing.T) {
	h := newMetricsHandler(t)
	for _, q := range []string{
		"metric=cpu&scope=node&range=24h&step=30s",
		"metric=memory&scope=namespace&range=1s",
	} {
		if rec := doMetrics(h, q, "superadmin"); rec.Code != http.StatusOK {
			t.Fatalf("%s: status=%d body=%s", q, rec.Code, rec.Body.String())
		}
	}
}

// metricsBody est la forme JSON attendue de /api/metrics, pour les assertions de test.
type metricsBody struct {
	Metric string `json:"metric"`
	Unit   string `json:"unit"`
	Series []struct {
		Labels map[string]string `json:"labels"`
		Points [][2]float64      `json:"points"`
	} `json:"series"`
}

func TestMetricsJSONShapeNodePercent(t *testing.T) {
	h := newMetricsHandler(t)
	rec := doMetrics(h, "metric=cpu&scope=node", "superadmin")
	if rec.Code != 200 {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	var body metricsBody
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("json invalide: %v", err)
	}
	if body.Metric != "cpu" || body.Unit != "percent" {
		t.Fatalf("metric=%q unit=%q, veut cpu/percent", body.Metric, body.Unit)
	}
	if len(body.Series) != 1 {
		t.Fatalf("series=%d, veut 1", len(body.Series))
	}
	s := body.Series[0]
	if s.Labels["scope"] != "node" || s.Labels["name"] != "n1" {
		t.Fatalf("labels=%v", s.Labels)
	}
	if len(s.Points) != 2 {
		t.Fatalf("points=%d, veut 2", len(s.Points))
	}
	// Chaque point est un couple [unix secondes, valeur], dans l'ordre chronologique.
	if s.Points[0][0] != float64(metricsNow.Add(-10*time.Minute).Unix()) || s.Points[0][1] != 40 {
		t.Fatalf("premier point = %v", s.Points[0])
	}
	if s.Points[1][0] <= s.Points[0][0] {
		t.Fatalf("points non chronologiques : %v", s.Points)
	}
}

func TestMetricsUnitsForNamespaceAndApp(t *testing.T) {
	h := newMetricsHandler(t)
	tests := []struct {
		query     string
		wantUnit  string
		wantName  string
		wantValue float64
	}{
		{query: "metric=cpu&scope=namespace", wantUnit: "millicores", wantName: "shop", wantValue: 550},
		{query: "metric=memory&scope=namespace", wantUnit: "bytes", wantName: "shop", wantValue: 1024},
		{query: "metric=cpu&scope=app", wantUnit: "millicores", wantName: "shop/api", wantValue: 500},
	}
	for _, tt := range tests {
		t.Run(tt.query, func(t *testing.T) {
			rec := doMetrics(h, tt.query, "superadmin")
			var body metricsBody
			if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
				t.Fatalf("json invalide: %v", err)
			}
			if body.Unit != tt.wantUnit {
				t.Fatalf("unit=%q, veut %q", body.Unit, tt.wantUnit)
			}
			if len(body.Series) != 1 || body.Series[0].Labels["name"] != tt.wantName {
				t.Fatalf("series=%+v, veut une série %q", body.Series, tt.wantName)
			}
			if body.Series[0].Points[0][1] != tt.wantValue {
				t.Fatalf("valeur=%v, veut %v", body.Series[0].Points[0][1], tt.wantValue)
			}
		})
	}
}

func TestMetricsNameFilter(t *testing.T) {
	h := newMetricsHandler(t)
	rec := doMetrics(h, "metric=cpu&scope=namespace&name=other", "superadmin")
	var body metricsBody
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("json invalide: %v", err)
	}
	if body.Series == nil || len(body.Series) != 0 {
		t.Fatalf("series=%+v, veut un tableau vide", body.Series)
	}
}

func TestMetricsEmptyAndNilSourceEncodeAsArray(t *testing.T) {
	// Sans source de métriques, la route répond des séries vides plutôt que de planter.
	h := NewHandler(watch.NewStore(), repair.NewHistory(10), fakeLinks{}, "X-Groups")
	rec := doMetrics(h, "metric=cpu&scope=node", "superadmin")
	if rec.Code != 200 {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"series":[]`) {
		t.Fatalf("body=%s, veut une liste vide et non null", rec.Body.String())
	}
}
