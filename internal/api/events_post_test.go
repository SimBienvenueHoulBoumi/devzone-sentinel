package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/SimBienvenueHoulBoumi/devzone-sentinel/internal/events"
)

// probeToken est le jeton de sonde des tests.
const probeToken = "jeton-factice"

// validProbeBody est un corps de sonde valide ; les tests en dérivent une variante.
const validProbeBody = `{"probe":"nginx","kind":"info","severity":"warning","subject":"web","message":"ok"}`

// postProbe exécute POST /api/events avec l'en-tête Authorization donné (vide = absent).
func postProbe(h *Handler, auth, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "/api/events", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if auth != "" {
		req.Header.Set("Authorization", auth)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

// bearer construit un en-tête Authorization « Bearer » avec le jeton donné.
func bearer(token string) string {
	return "Bearer " + token
}

// assertJSONError vérifie un code HTTP, un Content-Type JSON et le corps {"error": code}.
func assertJSONError(t *testing.T, rec *httptest.ResponseRecorder, status int, code string) {
	t.Helper()
	if rec.Code != status {
		t.Fatalf("status=%d, want %d (body %s)", rec.Code, status, rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); ct != "application/json; charset=utf-8" {
		t.Fatalf("content-type=%q", ct)
	}
	if got := strings.TrimSpace(rec.Body.String()); got != `{"error":"`+code+`"}` {
		t.Fatalf("body=%q, want {\"error\":%q}", got, code)
	}
}

func TestProbePostRouteDisabledWithoutToken(t *testing.T) {
	// Sans jeton configuré, la route n'existe pas : 404, même avec un jeton présenté.
	h, bus := newEventsHandler(t, "")
	rec := postProbe(h, bearer("n-importe-quoi"), validProbeBody)
	assertJSONError(t, rec, http.StatusNotFound, "not_found")
	if n := len(bus.Recent(10)); n != 0 {
		t.Fatalf("event recorded although the route is disabled")
	}
}

func TestProbePostAuthentication(t *testing.T) {
	h, bus := newEventsHandler(t, probeToken)
	tests := []struct {
		name string
		auth string
	}{
		{name: "missing header", auth: ""},
		{name: "jeton faux", auth: bearer("jeton-faux")},
		{name: "token prefix of the right one", auth: bearer(probeToken[:5])},
		{name: "longer token", auth: bearer(probeToken + "x")},
		{name: "wrong scheme", auth: "Basic " + probeToken},
		{name: "scheme without token", auth: "Bearer "},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec := postProbe(h, tt.auth, validProbeBody)
			assertJSONError(t, rec, http.StatusUnauthorized, "unauthorized")
			if rec.Header().Get("WWW-Authenticate") == "" {
				t.Fatalf("WWW-Authenticate missing on 401")
			}
		})
	}
	if n := len(bus.Recent(10)); n != 0 {
		t.Fatalf("%d event(s) recorded without authentication", n)
	}
}

func TestProbePostIgnoresGroupsHeader(t *testing.T) {
	// L'en-tête des groupes ne vaut pas authentification de sonde : superadmin seul ne suffit pas.
	h, _ := newEventsHandler(t, probeToken)
	req := httptest.NewRequest(http.MethodPost, "/api/events", strings.NewReader(validProbeBody))
	req.Header.Set("X-Groups", "superadmin")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	assertJSONError(t, rec, http.StatusUnauthorized, "unauthorized")
}

func TestProbePostStoresEventWithForcedSource(t *testing.T) {
	h, bus := newEventsHandler(t, probeToken)

	// La sonde tente d'usurper la source « sentinel » : le serveur la force à probe:<nom>.
	body := `{"probe":"nginx","source":"sentinel","kind":"info","severity":"warning","subject":"web","message":"ok"}`
	rec := postProbe(h, bearer(probeToken), body)
	if rec.Code != http.StatusCreated {
		t.Fatalf("status=%d, want 201 (body %s)", rec.Code, rec.Body.String())
	}

	var stored events.Event
	if err := json.Unmarshal(rec.Body.Bytes(), &stored); err != nil {
		t.Fatalf("non-JSON answer: %v", err)
	}
	if stored.Source != "probe:nginx" || stored.ID == "" || stored.Kind != events.KindInfo || stored.Subject != "web" {
		t.Fatalf("returned event=%+v", stored)
	}
	got := bus.Recent(1)
	if len(got) != 1 || got[0].ID != stored.ID || got[0].Source != "probe:nginx" {
		t.Fatalf("bus=%+v, want the stored event", got)
	}
}

func TestProbePostValidation(t *testing.T) {
	h, bus := newEventsHandler(t, probeToken)
	long200 := strings.Repeat("s", 201)
	long1024 := strings.Repeat("m", 1025)
	tests := []struct {
		name string
		body string
	}{
		{name: "JSON invalide", body: `{"probe":`},
		{name: "empty body", body: ``},
		{name: "deux objets JSON", body: validProbeBody + validProbeBody},
		{name: "empty probe name", body: `{"probe":"","kind":"info","severity":"info","message":"m"}`},
		{name: "probe name with uppercase", body: `{"probe":"Nginx","kind":"info","severity":"info","message":"m"}`},
		{name: "probe name with space", body: `{"probe":"my probe","kind":"info","severity":"info","message":"m"}`},
		{name: "unknown kind", body: `{"probe":"nginx","kind":"explosion","severity":"info","message":"m"}`},
		{name: "unknown severity", body: `{"probe":"nginx","kind":"info","severity":"fatal","message":"m"}`},
		{name: "missing message", body: `{"probe":"nginx","kind":"info","severity":"info"}`},
		{name: "sujet trop long", body: `{"probe":"nginx","kind":"info","severity":"info","subject":"` + long200 + `","message":"m"}`},
		{name: "message trop long", body: `{"probe":"nginx","kind":"info","severity":"info","message":"` + long1024 + `"}`},
		{name: "field of the wrong type", body: `{"probe":42,"kind":"info","severity":"info","message":"m"}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec := postProbe(h, bearer(probeToken), tt.body)
			assertJSONError(t, rec, http.StatusBadRequest, "bad_request")
		})
	}
	if n := len(bus.Recent(100)); n != 0 {
		t.Fatalf("%d invalid event(s) recorded", n)
	}
}

func TestProbePostRejectsOversizedBody(t *testing.T) {
	h, bus := newEventsHandler(t, probeToken)
	// Corps juste au-dessus de la limite de 4 Kio : 413, et rien n'est enregistré.
	big := `{"probe":"nginx","kind":"info","severity":"info","message":"` + strings.Repeat("a", probeBodyLimit) + `"}`
	rec := postProbe(h, bearer(probeToken), big)
	assertJSONError(t, rec, http.StatusRequestEntityTooLarge, "payload_too_large")
	if n := len(bus.Recent(10)); n != 0 {
		t.Fatalf("too large body recorded")
	}
}

func TestProbePostAcceptsBodyAtLimit(t *testing.T) {
	h, _ := newEventsHandler(t, probeToken)
	// Corps exactement à la limite : le remplissage passe par un champ inconnu (ignoré), pour que
	// seule la taille en octets du corps soit testée, et non la limite du message.
	base := `{"probe":"nginx","kind":"info","severity":"info","message":"ok","pad":"`
	tail := `"}`
	pad := probeBodyLimit - len(base) - len(tail)
	body := base + strings.Repeat("a", pad) + tail
	if len(body) != probeBodyLimit {
		t.Fatalf("test body size=%d", len(body))
	}
	if rec := postProbe(h, bearer(probeToken), body); rec.Code != http.StatusCreated {
		t.Fatalf("status=%d, want 201 for a body exactly at the limit", rec.Code)
	}
}

func TestProbePostRateLimit(t *testing.T) {
	h, _ := newEventsHandler(t, probeToken)
	clock := &fakeClock{now: eventsNow}
	h.probeLimit = newTokenBucket(probeRatePerMinute, time.Minute, clock.Now)

	// Une rafale de 60 requêtes passe ; la 61e est refusée.
	for i := 1; i <= probeRatePerMinute; i++ {
		if rec := postProbe(h, bearer(probeToken), validProbeBody); rec.Code != http.StatusCreated {
			t.Fatalf("request %d: status=%d, want 201", i, rec.Code)
		}
	}
	assertJSONError(t, postProbe(h, bearer(probeToken), validProbeBody), http.StatusTooManyRequests, "rate_limited")

	// Une seconde plus tard, un jeton est rechargé : une requête passe à nouveau.
	clock.Advance(time.Second)
	if rec := postProbe(h, bearer(probeToken), validProbeBody); rec.Code != http.StatusCreated {
		t.Fatalf("after 1 s: status=%d, want 201", rec.Code)
	}
	assertJSONError(t, postProbe(h, bearer(probeToken), validProbeBody), http.StatusTooManyRequests, "rate_limited")
}

func TestProbePostUnauthenticatedDoesNotConsumeQuota(t *testing.T) {
	h, _ := newEventsHandler(t, probeToken)
	clock := &fakeClock{now: eventsNow}
	h.probeLimit = newTokenBucket(2, time.Minute, clock.Now)

	// Les requêtes sans jeton sont refusées avant le débit : elles ne doivent pas épuiser le quota de la sonde.
	for i := 0; i < 5; i++ {
		postProbe(h, bearer("wrong"), validProbeBody)
	}
	if rec := postProbe(h, bearer(probeToken), validProbeBody); rec.Code != http.StatusCreated {
		t.Fatalf("status=%d, want 201: the quota must only count authenticated requests", rec.Code)
	}
}

func TestTokenBucketRefillsOverTime(t *testing.T) {
	clock := &fakeClock{now: eventsNow}
	b := newTokenBucket(3, time.Minute, clock.Now)
	for i := 0; i < 3; i++ {
		if !b.allow() {
			t.Fatalf("token %d refused, want 3 tokens at start", i+1)
		}
	}
	if b.allow() {
		t.Fatalf("fourth request accepted without refill")
	}
	// Une recharge complète (minute) ne dépasse jamais la capacité.
	clock.Advance(10 * time.Minute)
	for i := 0; i < 3; i++ {
		if !b.allow() {
			t.Fatalf("after refill, token %d refused", i+1)
		}
	}
	if b.allow() {
		t.Fatalf("the refill went over the capacity")
	}
}

// Pourquoi : la liste des alertes encore vues remplace une fin perdue ; elle ne doit rien fermer d'autre que celles de sa sonde.
func TestProbeConfirmsItsOpenAlerts(t *testing.T) {
	h, bus := newEventsHandler(t, probeToken)
	for _, p := range []string{"access", "http"} {
		rec := postProbe(h, bearer(probeToken), `{"probe":"`+p+`","kind":"app_unhealthy","severity":"critical","subject":"`+p+`","message":"down"}`)
		if rec.Code != http.StatusCreated {
			t.Fatalf("status=%d", rec.Code)
		}
	}
	rec := postProbe(h, bearer(probeToken), `{"probe":"access","open":[{"kind":"saturation_start","severity":"warning","subject":"node","message":"full"}]}`)
	if got := strings.TrimSpace(rec.Body.String()); rec.Code != http.StatusOK || got != `{"closed":1,"opened":1}` {
		t.Fatalf("status=%d body=%s", rec.Code, got)
	}
	if e := bus.Recent(1)[0]; e.Kind != events.KindAppRecovered || e.Subject != "access" {
		t.Errorf("last event = %+v", e)
	}
	before := len(bus.Recent(100))
	alert := `{"kind":"app_unhealthy","severity":"critical","subject":"s","message":"m"}`
	for name, body := range map[string]string{
		"bad probe":    `{"probe":"../x","open":[]}`,
		"end kind":     `{"probe":"access","open":[{"kind":"app_recovered","severity":"info","subject":"s","message":"m"}]}`,
		"console kind": `{"probe":"access","open":[{"kind":"node_pressure_start","severity":"info","subject":"s","message":"m"}]}`,
		"no subject":   `{"probe":"access","open":[{"kind":"app_unhealthy","severity":"info","message":"m"}]}`,
		"too many":     `{"probe":"access","open":[` + strings.Repeat(alert+",", probeOpenMax) + alert + `]}`,
	} {
		if rec := postProbe(h, bearer(probeToken), body); rec.Code != http.StatusBadRequest {
			t.Errorf("%s: status=%d, want 400", name, rec.Code)
		}
	}
	if rec := postProbe(h, bearer("jeton-faux"), `{"probe":"http","open":[]}`); rec.Code != http.StatusUnauthorized {
		t.Errorf("wrong token: status=%d", rec.Code)
	}
	if n := len(bus.Recent(100)); n != before {
		t.Errorf("a refused list published %d events", n-before)
	}
}
