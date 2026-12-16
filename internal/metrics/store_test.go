package metrics

import (
	"testing"
	"time"
)

// t0 est aligné sur la minute, pour que les tranches de rééchantillonnage tombent juste.
var t0 = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

func TestRingKeepsOnlyWindow(t *testing.T) {
	// Rétention 1 h à 30 s : le tampon garde 121 points, les plus récents.
	store := NewStore(time.Hour, 30*time.Second)
	key := SeriesKey{Metric: MetricCPU, Scope: ScopeNode, Name: "n1", Unit: UnitPercent}
	for i := 0; i < 200; i++ {
		store.Append(key, t0.Add(time.Duration(i)*30*time.Second), float64(i))
	}
	now := t0.Add(199 * 30 * time.Second)

	got := store.Query(Query{Metric: MetricCPU, Scope: ScopeNode, Unit: UnitPercent, From: now.Add(-time.Hour), To: now})
	if len(got) != 1 {
		t.Fatalf("series = %d, veut 1", len(got))
	}
	pts := got[0].Points
	// Fenêtre [now-1h, now] : indices 79 à 199 inclus, soit 121 points.
	if len(pts) != 121 {
		t.Fatalf("points = %d, veut 121", len(pts))
	}
	if pts[0].Value != 79 || pts[len(pts)-1].Value != 199 {
		t.Fatalf("bornes = %v..%v, veut 79..199", pts[0].Value, pts[len(pts)-1].Value)
	}
	// L'ordre chronologique doit survivre à l'écrasement circulaire.
	for i := 1; i < len(pts); i++ {
		if !pts[i].Time.After(pts[i-1].Time) {
			t.Fatalf("points non chronologiques à l'indice %d", i)
		}
	}
}

func TestQueryRangeFilter(t *testing.T) {
	store := NewStore(time.Hour, 30*time.Second)
	key := SeriesKey{Metric: MetricMemory, Scope: ScopeNamespace, Name: "shop", Unit: UnitBytes}
	store.Append(key, t0, 1)
	store.Append(key, t0.Add(30*time.Second), 2)
	store.Append(key, t0.Add(60*time.Second), 3)

	got := store.Query(Query{Metric: MetricMemory, Scope: ScopeNamespace, Unit: UnitBytes, From: t0.Add(30 * time.Second), To: t0.Add(60 * time.Second)})
	if len(got) != 1 || len(got[0].Points) != 2 {
		t.Fatalf("resultat inattendu : %+v", got)
	}
	if got[0].Points[0].Value != 2 || got[0].Points[1].Value != 3 {
		t.Fatalf("valeurs = %v, %v ; veut 2, 3", got[0].Points[0].Value, got[0].Points[1].Value)
	}
}

func TestQueryResamplesByAverage(t *testing.T) {
	store := NewStore(time.Hour, 30*time.Second)
	key := SeriesKey{Metric: MetricCPU, Scope: ScopeApp, Name: "shop/api", Unit: UnitMillicores}
	// Deux tranches de 60 s : [t0, t0+60) contient 1 et 2 ; [t0+60, t0+120) contient 3 et 5.
	store.Append(key, t0, 1)
	store.Append(key, t0.Add(30*time.Second), 2)
	store.Append(key, t0.Add(60*time.Second), 3)
	store.Append(key, t0.Add(90*time.Second), 5)

	got := store.Query(Query{Metric: MetricCPU, Scope: ScopeApp, Unit: UnitMillicores, From: t0, To: t0.Add(2 * time.Minute), Step: time.Minute})
	if len(got) != 1 || len(got[0].Points) != 2 {
		t.Fatalf("resultat inattendu : %+v", got)
	}
	p := got[0].Points
	if !p[0].Time.Equal(t0) || p[0].Value != 1.5 {
		t.Fatalf("tranche 0 = %v @ %v ; veut 1.5 @ %v", p[0].Value, p[0].Time, t0)
	}
	if !p[1].Time.Equal(t0.Add(time.Minute)) || p[1].Value != 4 {
		t.Fatalf("tranche 1 = %v @ %v ; veut 4 @ %v", p[1].Value, p[1].Time, t0.Add(time.Minute))
	}
}

func TestQueryFiltersByNameAndUnit(t *testing.T) {
	store := NewStore(time.Hour, 30*time.Second)
	store.Append(SeriesKey{Metric: MetricCPU, Scope: ScopeNode, Name: "n1", Unit: UnitPercent}, t0, 10)
	store.Append(SeriesKey{Metric: MetricCPU, Scope: ScopeNode, Name: "n2", Unit: UnitPercent}, t0, 20)
	store.Append(SeriesKey{Metric: MetricCPU, Scope: ScopeNode, Name: "n1", Unit: UnitMillicores}, t0, 999)

	q := Query{Metric: MetricCPU, Scope: ScopeNode, Unit: UnitPercent, Name: "n2", From: t0.Add(-time.Hour), To: t0.Add(time.Hour)}
	got := store.Query(q)
	if len(got) != 1 || got[0].Key.Name != "n2" || got[0].Points[0].Value != 20 {
		t.Fatalf("filtre par nom : %+v", got)
	}

	q.Name = ""
	if n := len(store.Query(q)); n != 2 {
		t.Fatalf("sans filtre de nom : %d séries, veut 2 (l'unité brute est exclue)", n)
	}
}

func TestImportDropsPointsOutsideWindow(t *testing.T) {
	now := t0
	store := NewStore(time.Hour, 30*time.Second)
	key := SeriesKey{Metric: MetricCPU, Scope: ScopeNode, Name: "n1", Unit: UnitPercent}
	store.Import([]SeriesData{{Key: key, Points: []Point{
		{Time: now.Add(-2 * time.Hour), Value: 1}, // hors fenêtre : ignoré
		{Time: now.Add(-30 * time.Minute), Value: 2},
	}}}, now)

	got := store.Query(Query{Metric: MetricCPU, Scope: ScopeNode, Unit: UnitPercent, From: now.Add(-24 * time.Hour), To: now.Add(time.Hour)})
	if len(got) != 1 || len(got[0].Points) != 1 || got[0].Points[0].Value != 2 {
		t.Fatalf("import : %+v, veut un seul point (valeur 2)", got)
	}
}
