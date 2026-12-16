package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/SimBienvenueHoulBoumi/devzone-sentinel/internal/events"
	"github.com/SimBienvenueHoulBoumi/devzone-sentinel/internal/repair"
	"github.com/SimBienvenueHoulBoumi/devzone-sentinel/internal/watch"
)

// eventsNow est l'instant fixe des événements de test.
var eventsNow = time.Date(2026, 1, 1, 1, 0, 0, 0, time.UTC)

// fakeClock est une horloge figée qu'un test peut avancer, pour le débit des sondes.
type fakeClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

// newEventsHandler crée un handler branché sur un bus réel, avec le jeton de sonde donné.
// Le battement de cœur est court pour que les tests de flux n'attendent pas 25 s.
func newEventsHandler(t *testing.T, probeToken string) (*Handler, *events.Bus) {
	t.Helper()
	bus := events.NewBus(events.DefaultCapacity, func() time.Time { return eventsNow })
	h := NewHandler(watch.NewStore(), repair.NewHistory(10), fakeLinks{}, "X-Groups").WithEvents(bus, probeToken)
	h.Now = func() time.Time { return eventsNow }
	h.Heartbeat = 20 * time.Millisecond
	return h, bus
}

// publishTestEvents ajoute n événements numérotés « e1 », « e2 », … dans le bus.
func publishTestEvents(bus *events.Bus, n int) {
	for i := 1; i <= n; i++ {
		bus.Publish(events.Event{Source: events.SourceSentinel, Kind: events.KindInfo, Severity: events.SeverityInfo, Message: fmt.Sprintf("e%d", i)})
	}
}

// doEvents exécute GET /api/events avec les groupes et la requête donnés.
func doEvents(h *Handler, query, groups string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, "/api/events?"+query, nil)
	if groups != "" {
		req.Header.Set("X-Groups", groups)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestEventsAccessMatrix(t *testing.T) {
	h, _ := newEventsHandler(t, "")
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
			rec := doEvents(h, "", tt.groups)
			if rec.Code != tt.want {
				t.Fatalf("status=%d want %d body=%s", rec.Code, tt.want, rec.Body.String())
			}
			if tt.want == http.StatusForbidden && strings.TrimSpace(rec.Body.String()) != `{"error":"forbidden"}` {
				t.Fatalf("corps 403 = %q", rec.Body.String())
			}
		})
	}
}

func TestEventsNewestFirstAndDefaultLimit(t *testing.T) {
	h, bus := newEventsHandler(t, "")
	publishTestEvents(bus, 150)

	rec := doEvents(h, "", "superadmin")
	var got []events.Event
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("json invalide: %v", err)
	}
	if len(got) != 100 {
		t.Fatalf("len=%d, veut 100 (défaut)", len(got))
	}
	if got[0].Message != "e150" || got[99].Message != "e51" {
		t.Fatalf("ordre: premier=%q dernier=%q, veut e150 puis e51", got[0].Message, got[99].Message)
	}
	if got[0].Time.Location() != time.UTC || got[0].Source != events.SourceSentinel {
		t.Fatalf("événement mal formé: %+v", got[0])
	}
}

func TestEventsLimitBoundedAndInvalidIgnored(t *testing.T) {
	h, bus := newEventsHandler(t, "")
	publishTestEvents(bus, 1005)

	tests := []struct {
		query string
		want  int
	}{
		{query: "limit=5", want: 5},
		{query: "limit=5000", want: 1000},
		{query: "limit=abc", want: 100},
		{query: "limit=-3", want: 100},
		{query: "limit=0", want: 100},
	}
	for _, tt := range tests {
		t.Run(tt.query, func(t *testing.T) {
			rec := doEvents(h, tt.query, "superadmin")
			var got []events.Event
			if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
				t.Fatalf("json invalide: %v", err)
			}
			if len(got) != tt.want {
				t.Fatalf("len=%d, veut %d", len(got), tt.want)
			}
		})
	}
}

func TestEventsEmptyEncodesAsArray(t *testing.T) {
	h, _ := newEventsHandler(t, "")
	rec := doEvents(h, "", "superadmin")
	if strings.TrimSpace(rec.Body.String()) != "[]" {
		t.Fatalf("body=%q, veut []", rec.Body.String())
	}

	// Sans bus branché, la liste est aussi vide plutôt qu'en erreur.
	bare := NewHandler(watch.NewStore(), repair.NewHistory(10), fakeLinks{}, "X-Groups")
	if rec := doEvents(bare, "", "superadmin"); strings.TrimSpace(rec.Body.String()) != "[]" {
		t.Fatalf("sans bus: body=%q, veut []", rec.Body.String())
	}
}

func TestEventsRejectsUnsupportedMethod(t *testing.T) {
	h, _ := newEventsHandler(t, "tok")
	req := httptest.NewRequest(http.MethodPut, "/api/events", nil)
	req.Header.Set("X-Groups", "superadmin")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("status=%d, veut 405", rec.Code)
	}
	if got := rec.Header().Get("Allow"); got != "GET, POST" {
		t.Fatalf("Allow=%q", got)
	}
	if strings.TrimSpace(rec.Body.String()) != `{"error":"method_not_allowed"}` {
		t.Fatalf("corps=%q", rec.Body.String())
	}
}
