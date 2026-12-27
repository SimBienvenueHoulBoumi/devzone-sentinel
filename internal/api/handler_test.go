package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/SimBienvenueHoulBoumi/devzone-sentinel/internal/links"
	"github.com/SimBienvenueHoulBoumi/devzone-sentinel/internal/repair"
	"github.com/SimBienvenueHoulBoumi/devzone-sentinel/internal/watch"
)

type fakeLinks struct{ items []links.Link }

func (f fakeLinks) Links() []links.Link { return f.items }

func newHandler(t *testing.T) *Handler {
	t.Helper()
	store := watch.NewStore()
	h := repair.NewHistory(10)
	return NewHandler(store, h, fakeLinks{}, "X-Groups")
}

func TestAccessMatrix(t *testing.T) {
	handler := newHandler(t)

	tests := []struct {
		name   string
		path   string
		header string
		want   int
	}{
		{name: "me no group", path: "/api/me", header: "", want: 200},
		{name: "me portal", path: "/api/me", header: "portal", want: 200},
		{name: "me superadmin", path: "/api/me", header: "superadmin", want: 200},
		{name: "me other", path: "/api/me", header: "other", want: 200},
		{name: "me malformed", path: "/api/me", header: " , , ", want: 200},
		{name: "links portal", path: "/api/links", header: "portal", want: 200},
		{name: "links legacy portail", path: "/api/links", header: "portail", want: 200},
		{name: "links superadmin", path: "/api/links", header: "superadmin", want: 200},
		{name: "links other", path: "/api/links", header: "other", want: 403},
		{name: "links missing", path: "/api/links", header: "", want: 403},
		{name: "links malformed", path: "/api/links", header: " , , ", want: 403},
		{name: "apps superadmin", path: "/api/apps", header: "superadmin", want: 200},
		{name: "apps portal", path: "/api/apps", header: "portal", want: 403},
		{name: "apps other", path: "/api/apps", header: "other", want: 403},
		{name: "apps missing", path: "/api/apps", header: "", want: 403},
		{name: "history superadmin", path: "/api/history", header: "superadmin", want: 200},
		{name: "history portal", path: "/api/history", header: "portal", want: 403},
		{name: "history other", path: "/api/history", header: "other", want: 403},
		{name: "history missing", path: "/api/history", header: "", want: 403},
		{name: "healthz public", path: "/healthz", header: "", want: 200},
		{name: "healthz with group", path: "/healthz", header: "portal", want: 200},
		{name: "root 404", path: "/", header: "", want: 404},
		{name: "unknown 404", path: "/api/unknown", header: "superadmin", want: 404},
		{name: "csv groups links", path: "/api/links", header: "team, portal, x", want: 200},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, tt.path, nil)
			if tt.header != "" {
				req.Header.Set("X-Groups", tt.header)
			}
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			if rec.Code != tt.want {
				t.Fatalf("status=%d want %d body=%s", rec.Code, tt.want, rec.Body.String())
			}
		})
	}
}

func TestMeJSON(t *testing.T) {
	handler := newHandler(t)
	req := httptest.NewRequest(http.MethodGet, "/api/me", nil)
	req.Header.Set("X-Groups", "superadmin, portal")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != 200 {
		t.Fatalf("status=%d", rec.Code)
	}
	if rec.Header().Get("Content-Type") != "application/json; charset=utf-8" {
		t.Fatalf("content-type=%q", rec.Header().Get("Content-Type"))
	}
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("invalid json: %v", err)
	}
	gotGroups, _ := body["groups"].([]any)
	if len(gotGroups) != 2 {
		t.Fatalf("groups=%v", gotGroups)
	}
	if body["canPortal"] != true || body["canSupervise"] != true {
		t.Fatalf("flags=%v %v", body["canPortal"], body["canSupervise"])
	}
}

func TestMeNoGroup(t *testing.T) {
	handler := newHandler(t)
	req := httptest.NewRequest(http.MethodGet, "/api/me", nil)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != 200 {
		t.Fatalf("status=%d", rec.Code)
	}
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("invalid json: %v", err)
	}
	if body["canPortal"] != false || body["canSupervise"] != false {
		t.Fatalf("flags=%v %v", body["canPortal"], body["canSupervise"])
	}
}

func TestLinksJSON(t *testing.T) {
	handler := newHandler(t)
	handler.links = fakeLinks{items: []links.Link{
		{Name: "A", Description: "d", Group: "G1", URL: "https://a.example.com/"},
	}}
	req := httptest.NewRequest(http.MethodGet, "/api/links", nil)
	req.Header.Set("X-Groups", "portal")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != 200 {
		t.Fatalf("status=%d", rec.Code)
	}
	var body []map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("invalid json: %v", err)
	}
	if len(body) != 1 {
		t.Fatalf("len=%d", len(body))
	}
	if body[0]["name"] != "A" || body[0]["group"] != "G1" || body[0]["url"] != "https://a.example.com/" {
		t.Fatalf("unexpected: %+v", body[0])
	}
}

func TestLinksForbidden(t *testing.T) {
	handler := newHandler(t)
	req := httptest.NewRequest(http.MethodGet, "/api/links", nil)
	req.Header.Set("X-Groups", "other")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != 403 {
		t.Fatalf("status=%d", rec.Code)
	}
	var body map[string]string
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("invalid json: %v", err)
	}
	if body["error"] != "forbidden" {
		t.Fatalf("error=%q", body["error"])
	}
}

func TestAppsJSON(t *testing.T) {
	store := watch.NewStore()
	now := time.Date(2026, 1, 1, 1, 0, 0, 0, time.UTC)
	key := watch.AppKey{Kind: watch.KindDeployment, Namespace: "ns", Name: "api"}
	store.Update(watch.AppState{Key: key, Healthy: false, Reason: watch.ReasonNotReady, Since: now.Add(-20 * time.Minute)})
	h := repair.NewHistory(10)
	h.Add(repair.Entry{Time: now.Add(-30 * time.Minute), Key: key, Action: repair.ActionRestart, Reason: watch.ReasonNotReady, Result: "ok"})
	h.Add(repair.Entry{Time: now.Add(-5 * time.Minute), Key: key, Action: repair.ActionRestart, Reason: watch.ReasonNotReady, Result: "ok"})

	handler := NewHandler(store, h, fakeLinks{}, "X-Groups")
	handler.Now = func() time.Time { return now }

	req := httptest.NewRequest(http.MethodGet, "/api/apps", nil)
	req.Header.Set("X-Groups", "superadmin")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != 200 {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	var body []map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("invalid json: %v", err)
	}
	if len(body) != 1 {
		t.Fatalf("len=%d", len(body))
	}
	if body[0]["namespace"] != "ns" || body[0]["name"] != "api" || body[0]["kind"] != "Deployment" || body[0]["healthy"] != false {
		t.Fatalf("unexpected: %+v", body[0])
	}
	if body[0]["repairsLastHour"] != float64(2) {
		t.Fatalf("repairsLastHour=%v", body[0]["repairsLastHour"])
	}
	if !strings.HasPrefix(body[0]["since"].(string), "2026-01-01T") {
		t.Fatalf("since=%v", body[0]["since"])
	}
}

func TestAppsForbidden(t *testing.T) {
	handler := newHandler(t)
	req := httptest.NewRequest(http.MethodGet, "/api/apps", nil)
	req.Header.Set("X-Groups", "portal")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != 403 {
		t.Fatalf("status=%d", rec.Code)
	}
	var body map[string]string
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("invalid json: %v", err)
	}
	if body["error"] != "forbidden" {
		t.Fatalf("error=%q", body["error"])
	}
}

func TestHistoryJSON(t *testing.T) {
	store := watch.NewStore()
	now := time.Date(2026, 1, 1, 1, 0, 0, 0, time.UTC)
	key := watch.AppKey{Kind: watch.KindDeployment, Namespace: "ns", Name: "api"}
	h := repair.NewHistory(10)
	h.Add(repair.Entry{Time: now.Add(-30 * time.Minute), Key: key, Action: repair.ActionRestart, Reason: watch.ReasonNotReady, Result: "ok", DryRun: false})
	h.Add(repair.Entry{Time: now.Add(-5 * time.Minute), Key: key, Action: repair.ActionRestart, Reason: watch.ReasonNotReady, Result: "ko", DryRun: true})

	handler := NewHandler(store, h, fakeLinks{}, "X-Groups")
	handler.Now = func() time.Time { return now }

	req := httptest.NewRequest(http.MethodGet, "/api/history", nil)
	req.Header.Set("X-Groups", "superadmin")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != 200 {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	var body []map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("invalid json: %v", err)
	}
	if len(body) != 2 {
		t.Fatalf("len=%d", len(body))
	}
	// plus récent d'abord
	if body[0]["action"] != "Restart" || body[0]["dryRun"] != true || body[0]["result"] != "ko" {
		t.Fatalf("unexpected first: %+v", body[0])
	}
	if body[1]["dryRun"] != false || body[1]["result"] != "ok" {
		t.Fatalf("unexpected second: %+v", body[1])
	}
	if !strings.HasPrefix(body[0]["time"].(string), "2026-01-01T") {
		t.Fatalf("time=%v", body[0]["time"])
	}
}

func TestHistoryLimitDefaultAndBound(t *testing.T) {
	store := watch.NewStore()
	now := time.Date(2026, 1, 1, 1, 0, 0, 0, time.UTC)
	key := watch.AppKey{Kind: watch.KindDeployment, Namespace: "ns", Name: "api"}
	h := repair.NewHistory(10)
	for i := 0; i < 10; i++ {
		h.Add(repair.Entry{Time: now.Add(-time.Duration(i) * time.Minute), Key: key, Action: repair.ActionRestart, Reason: watch.ReasonNotReady, Result: "ok"})
	}
	handler := NewHandler(store, h, fakeLinks{}, "X-Groups")

	// pas de limit : défaut 100, ici 10 entrées
	req := httptest.NewRequest(http.MethodGet, "/api/history", nil)
	req.Header.Set("X-Groups", "superadmin")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	var body []map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("invalid json: %v", err)
	}
	if len(body) != 10 {
		t.Fatalf("default len=%d want 10", len(body))
	}

	// limit=3
	req = httptest.NewRequest(http.MethodGet, "/api/history?limit=3", nil)
	req.Header.Set("X-Groups", "superadmin")
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("invalid json: %v", err)
	}
	if len(body) != 3 {
		t.Fatalf("limit len=%d want 3", len(body))
	}

	// limit=1000 borné à 500 (ici seulement 10 entrées, donc 10)
	req = httptest.NewRequest(http.MethodGet, "/api/history?limit=1000", nil)
	req.Header.Set("X-Groups", "superadmin")
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("invalid json: %v", err)
	}
	if len(body) != 10 {
		t.Fatalf("bounded len=%d want 10", len(body))
	}

	// limit invalide ignoré -> défaut 100
	req = httptest.NewRequest(http.MethodGet, "/api/history?limit=abc", nil)
	req.Header.Set("X-Groups", "superadmin")
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("invalid json: %v", err)
	}
	if len(body) != 10 {
		t.Fatalf("invalid limit len=%d want 10", len(body))
	}
}

func TestHistoryForbidden(t *testing.T) {
	handler := newHandler(t)
	req := httptest.NewRequest(http.MethodGet, "/api/history", nil)
	req.Header.Set("X-Groups", "portal")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != 403 {
		t.Fatalf("status=%d", rec.Code)
	}
	var body map[string]string
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("invalid json: %v", err)
	}
	if body["error"] != "forbidden" {
		t.Fatalf("error=%q", body["error"])
	}
}

// Les listes vides doivent sortir en "[]" (jamais "null") pour le frontend.
func TestEmptyListsEncodeAsArrays(t *testing.T) {
	handler := newHandler(t)
	cases := []struct {
		path   string
		header string
	}{
		{path: "/api/links", header: "portal"},
		{path: "/api/apps", header: "superadmin"},
		{path: "/api/history", header: "superadmin"},
	}
	for _, c := range cases {
		req := httptest.NewRequest(http.MethodGet, c.path, nil)
		req.Header.Set("X-Groups", c.header)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != 200 {
			t.Fatalf("path=%s status=%d", c.path, rec.Code)
		}
		if got := strings.TrimSpace(rec.Body.String()); got != "[]" {
			t.Fatalf("path=%s body=%q want []", c.path, got)
		}
	}
}

func TestMeEmptyGroupsEncodeAsArray(t *testing.T) {
	handler := newHandler(t)
	req := httptest.NewRequest(http.MethodGet, "/api/me", nil)
	req.Header.Set("X-Groups", " , , ")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("invalid json: %v", err)
	}
	groups, ok := body["groups"].([]any)
	if !ok || len(groups) != 0 {
		t.Fatalf("groups=%#v want empty array", body["groups"])
	}
}

func TestLinksShape(t *testing.T) {
	handler := newHandler(t)
	handler.links = fakeLinks{items: []links.Link{
		{Name: "A", Description: "d", Group: "G1", URL: "https://a.example.com/"},
	}}
	req := httptest.NewRequest(http.MethodGet, "/api/links", nil)
	req.Header.Set("X-Groups", "portal")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	var body []map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("invalid json: %v", err)
	}
	if len(body) != 1 || len(body[0]) != 4 {
		t.Fatalf("shape=%+v want exactly name/description/group/url", body)
	}
	for _, k := range []string{"name", "description", "group", "url"} {
		if _, ok := body[0][k]; !ok {
			t.Fatalf("missing key %q in %+v", k, body[0])
		}
	}
}

func TestHistoryLimitCap(t *testing.T) {
	now := time.Date(2026, 1, 1, 1, 0, 0, 0, time.UTC)
	key := watch.AppKey{Kind: watch.KindDeployment, Namespace: "ns", Name: "api"}
	h := repair.NewHistory(600)
	for i := 0; i < 510; i++ {
		h.Add(repair.Entry{Time: now.Add(-time.Duration(i) * time.Second), Key: key, Action: repair.ActionRestart, Reason: watch.ReasonNotReady, Result: "ok"})
	}
	handler := NewHandler(watch.NewStore(), h, fakeLinks{}, "X-Groups")

	cases := map[string]int{
		"/api/history":            100, // défaut
		"/api/history?limit=0":    100, // valeur non positive ignorée
		"/api/history?limit=-5":   100, // négative ignorée
		"/api/history?limit=7":    7,
		"/api/history?limit=1000": 500, // plafond
		"/api/history?limit=500":  500,
	}
	for path, want := range cases {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.Header.Set("X-Groups", "superadmin")
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != 200 {
			t.Fatalf("path=%s status=%d", path, rec.Code)
		}
		var body []map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatalf("path=%s invalid json: %v", path, err)
		}
		if len(body) != want {
			t.Fatalf("path=%s len=%d want %d", path, len(body), want)
		}
	}
}

func TestNotFoundJSON(t *testing.T) {
	handler := newHandler(t)
	for _, path := range []string{"/", "/api", "/api/", "/unknown", "/api/me/"} {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.Header.Set("X-Groups", "superadmin")
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != 404 {
			t.Fatalf("path=%s status=%d want 404", path, rec.Code)
		}
		if rec.Header().Get("Content-Type") != "application/json; charset=utf-8" {
			t.Fatalf("path=%s content-type=%q", path, rec.Header().Get("Content-Type"))
		}
		var body map[string]string
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatalf("path=%s invalid json: %v", path, err)
		}
		if body["error"] != "not_found" {
			t.Fatalf("path=%s error=%q", path, body["error"])
		}
	}
}

// Ancienne clé du rôle de la console : encore acceptée pendant la migration des accès.
func TestMeAcceptsTheLegacyPortalRole(t *testing.T) {
	handler := newHandler(t)
	req := httptest.NewRequest(http.MethodGet, "/api/me", nil)
	req.Header.Set("X-Groups", "portail")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("invalid json: %v", err)
	}
	if body["canPortal"] != true || body["canSupervise"] != false {
		t.Fatalf("flags=%v %v", body["canPortal"], body["canSupervise"])
	}
}
