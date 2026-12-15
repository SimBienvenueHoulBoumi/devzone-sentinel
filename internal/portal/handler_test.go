package portal

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/SimBienvenueHoulBoumi/devzone-sentinel/internal/repair"
	"github.com/SimBienvenueHoulBoumi/devzone-sentinel/internal/watch"
)

type fakeLinks struct{ items []Link }

func (f fakeLinks) Links() []Link { return f.items }

func TestAccessMatrix(t *testing.T) {
	store := watch.NewStore()
	h := repair.NewHistory(10)
	handler := NewHandler(store, h, fakeLinks{}, "X-Groups")

	tests := []struct {
		name   string
		path   string
		header string
		want   int
	}{
		{name: "root portail", path: "/", header: "portail", want: 200},
		{name: "root superadmin", path: "/", header: "superadmin", want: 200},
		{name: "root other", path: "/", header: "other", want: 403},
		{name: "root missing", path: "/", header: "", want: 403},
		{name: "root malformed spaces", path: "/", header: " , , ", want: 403},
		{name: "supervision superadmin", path: "/supervision", header: "superadmin", want: 200},
		{name: "supervision portail", path: "/supervision", header: "portail", want: 403},
		{name: "supervision missing", path: "/supervision", header: "", want: 403},
		{name: "healthz public", path: "/healthz", header: "", want: 200},
		{name: "healthz with group", path: "/healthz", header: "portail", want: 200},
		{name: "csv groups", path: "/", header: "team, portail, x", want: 200},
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

func TestPortalContentAndEscaping(t *testing.T) {
	store := watch.NewStore()
	h := repair.NewHistory(10)
	links := fakeLinks{items: []Link{
		{Name: "<b>XSS</b>", Description: "<script>", Group: "G1", URL: "https://x.example.com/"},
		{Name: "A", Description: "d", Group: "G1", URL: "https://a.example.com/"},
	}}
	handler := NewHandler(store, h, links, "X-Groups").(*Handler)
	handler.Now = func() time.Time { return time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC) }

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("X-Groups", "portail")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != 200 {
		t.Fatalf("status=%d", rec.Code)
	}
	body := rec.Body.String()
	if strings.Contains(body, "<b>XSS</b>") || strings.Contains(body, "<script>") {
		t.Fatalf("unescaped content: %s", body)
	}
	if !strings.Contains(body, "&lt;b&gt;XSS&lt;/b&gt;") {
		t.Fatalf("expected escaped name: %s", body)
	}
	if !strings.Contains(body, "https://a.example.com/") {
		t.Fatalf("missing link")
	}
}

func TestSupervisionContent(t *testing.T) {
	store := watch.NewStore()
	now := time.Date(2026, 1, 1, 1, 0, 0, 0, time.UTC)
	key := watch.AppKey{Kind: watch.KindDeployment, Namespace: "ns", Name: "api"}
	store.Update(watch.AppState{Key: key, Healthy: false, Reason: watch.ReasonNotReady, Since: now.Add(-20 * time.Minute)})
	h := repair.NewHistory(10)
	h.Add(repair.Entry{Time: now.Add(-30 * time.Minute), Key: key, Action: repair.ActionRestart, Reason: watch.ReasonNotReady, Result: "ok"})
	h.Add(repair.Entry{Time: now.Add(-5 * time.Minute), Key: key, Action: repair.ActionRestart, Reason: watch.ReasonNotReady, Result: "ok"})

	handler := NewHandler(store, h, fakeLinks{}, "X-Groups").(*Handler)
	handler.Now = func() time.Time { return now }

	req := httptest.NewRequest(http.MethodGet, "/supervision", nil)
	req.Header.Set("X-Groups", "superadmin")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != 200 {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	for _, want := range []string{"ns", "api", "Deployment", "NotReady", "2", "http-equiv=\"refresh\"", "ok"} {
		if !strings.Contains(body, want) {
			t.Fatalf("missing %q in body: %s", want, body)
		}
	}
}
