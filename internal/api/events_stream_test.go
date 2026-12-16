package api

import (
	"bufio"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/SimBienvenueHoulBoumi/devzone-sentinel/internal/events"
)

// lineTimeout borne l'attente d'une ligne du flux, pour qu'un test bloqué échoue au lieu de pendre.
const lineTimeout = 2 * time.Second

// pumpLines lit le flux ligne à ligne dans un canal. La goroutine s'arrête à la fin du flux ou à l'annulation de done.
// Pourquoi une goroutine dédiée : une lecture directe bloquerait le test si le serveur ne répond pas.
func pumpLines(t *testing.T, body io.Reader, done <-chan struct{}) <-chan string {
	t.Helper()
	out := make(chan string)
	go func() {
		defer close(out)
		sc := bufio.NewScanner(body)
		for sc.Scan() {
			select {
			case out <- sc.Text():
			case <-done:
				return
			}
		}
	}()
	return out
}

// nextLine attend la prochaine ligne du flux, ou échoue au bout de lineTimeout.
func nextLine(t *testing.T, lines <-chan string) string {
	t.Helper()
	select {
	case l, ok := <-lines:
		if !ok {
			t.Fatalf("flux terminé inopinément")
		}
		return l
	case <-time.After(lineTimeout):
		t.Fatalf("aucune ligne du flux dans le délai")
	}
	return ""
}

// nextEvent lit un événement SSE complet (jusqu'à la ligne vide) et renvoie son id et sa donnée.
// Les commentaires (battements de cœur) sont ignorés.
func nextEvent(t *testing.T, lines <-chan string) (id, data string) {
	t.Helper()
	for {
		l := nextLine(t, lines)
		switch {
		case strings.HasPrefix(l, ":"):
			continue
		case strings.HasPrefix(l, "id: "):
			id = strings.TrimPrefix(l, "id: ")
		case strings.HasPrefix(l, "data: "):
			data = strings.TrimPrefix(l, "data: ")
		case l == "":
			if id == "" && data == "" {
				continue
			}
			return id, data
		}
	}
}

// streamConn est une connexion SSE ouverte vers le serveur de test.
type streamConn struct {
	resp   *http.Response
	lines  <-chan string
	cancel context.CancelFunc
}

// openStream ouvre /api/events/stream en superadmin, avec un Last-Event-ID éventuel, et vérifie les en-têtes.
func openStream(t *testing.T, srv *httptest.Server, lastID string) *streamConn {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+"/api/events/stream", nil)
	if err != nil {
		cancel()
		t.Fatalf("requête: %v", err)
	}
	req.Header.Set("X-Groups", "superadmin")
	if lastID != "" {
		req.Header.Set("Last-Event-ID", lastID)
	}
	resp, err := srv.Client().Do(req)
	if err != nil {
		cancel()
		t.Fatalf("connexion au flux: %v", err)
	}
	if resp.StatusCode != http.StatusOK {
		cancel()
		t.Fatalf("status=%d, veut 200", resp.StatusCode)
	}
	if ct := resp.Header.Get("Content-Type"); ct != "text/event-stream" {
		cancel()
		t.Fatalf("content-type=%q, veut text/event-stream", ct)
	}
	done := make(chan struct{})
	t.Cleanup(func() { close(done) })
	return &streamConn{resp: resp, lines: pumpLines(t, resp.Body, done), cancel: cancel}
}

// waitFor attend qu'une condition devienne vraie, ou échoue au bout de lineTimeout.
func waitFor(t *testing.T, cond func() bool, msg string) {
	t.Helper()
	deadline := time.Now().Add(lineTimeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("délai dépassé : %s", msg)
}

func TestStreamRequiresSuperadmin(t *testing.T) {
	h, _ := newEventsHandler(t, "")
	srv := httptest.NewServer(h)
	defer srv.Close()

	req, _ := http.NewRequest(http.MethodGet, srv.URL+"/api/events/stream", nil)
	req.Header.Set("X-Groups", "portail")
	resp, err := srv.Client().Do(req)
	if err != nil {
		t.Fatalf("requête: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("status=%d, veut 403", resp.StatusCode)
	}
}

func TestStreamDeliversLiveEvents(t *testing.T) {
	h, bus := newEventsHandler(t, "")
	srv := httptest.NewServer(h)
	defer srv.Close()

	conn := openStream(t, srv, "")
	defer conn.cancel()
	waitFor(t, func() bool { return bus.SubscriberCount() == 1 }, "abonnement du flux")

	bus.Publish(events.Event{Source: events.SourceSentinel, Kind: events.KindAppUnhealthy, Severity: events.SeverityCritical, Subject: "shop/api", Message: "en erreur"})

	id, data := nextEvent(t, conn.lines)
	if id != "1" {
		t.Fatalf("id=%q, veut 1", id)
	}
	if !strings.Contains(data, `"kind":"app_unhealthy"`) || !strings.Contains(data, `"subject":"shop/api"`) {
		t.Fatalf("data=%s", data)
	}
}

func TestStreamSendsHeartbeat(t *testing.T) {
	h, _ := newEventsHandler(t, "")
	h.Heartbeat = 10 * time.Millisecond
	srv := httptest.NewServer(h)
	defer srv.Close()

	conn := openStream(t, srv, "")
	defer conn.cancel()

	// Aucun événement publié : seul le battement de cœur doit arriver.
	if l := nextLine(t, conn.lines); l != ": heartbeat" {
		t.Fatalf("ligne=%q, veut le battement de cœur", l)
	}
}

func TestStreamReplaysAfterLastEventID(t *testing.T) {
	h, bus := newEventsHandler(t, "")
	publishTestEvents(bus, 3)
	srv := httptest.NewServer(h)
	defer srv.Close()

	// Le client a déjà reçu l'événement 1 : il doit recevoir 2 et 3, puis les suivants en direct.
	conn := openStream(t, srv, "1")
	defer conn.cancel()

	if id, _ := nextEvent(t, conn.lines); id != "2" {
		t.Fatalf("premier replay id=%q, veut 2", id)
	}
	if id, _ := nextEvent(t, conn.lines); id != "3" {
		t.Fatalf("second replay id=%q, veut 3", id)
	}

	waitFor(t, func() bool { return bus.SubscriberCount() == 1 }, "abonnement après replay")
	publishTestEvents(bus, 1)
	if id, data := nextEvent(t, conn.lines); id != "4" || !strings.Contains(data, `"message":"e1"`) {
		t.Fatalf("événement en direct id=%q data=%s, veut id 4", id, data)
	}
}

func TestStreamClientDisconnectReleasesSubscriber(t *testing.T) {
	h, bus := newEventsHandler(t, "")
	srv := httptest.NewServer(h)

	conn := openStream(t, srv, "")
	waitFor(t, func() bool { return bus.SubscriberCount() == 1 }, "abonnement du flux")

	// Le client coupe : la requête est annulée et la réponse fermée.
	conn.cancel()
	_ = conn.resp.Body.Close()

	// Le détachement se fait dans le defer du handler : il ne peut avoir lieu qu'une fois le handler sorti.
	waitFor(t, func() bool { return bus.SubscriberCount() == 0 }, "détachement de l'abonné après déconnexion")

	// srv.Close attend la fin des handlers actifs : il ne revient que si le flux a bien pris fin.
	closed := make(chan struct{})
	go func() {
		srv.Close()
		close(closed)
	}()
	select {
	case <-closed:
	case <-time.After(lineTimeout):
		t.Fatalf("le handler SSE ne se termine pas après déconnexion (fuite de goroutine)")
	}
}

func TestStreamManyConnectionsLeaveNoSubscriber(t *testing.T) {
	h, bus := newEventsHandler(t, "")
	srv := httptest.NewServer(h)
	defer srv.Close()

	for i := 0; i < 20; i++ {
		conn := openStream(t, srv, "")
		waitFor(t, func() bool { return bus.SubscriberCount() == 1 }, "abonnement du flux")
		conn.cancel()
		_ = conn.resp.Body.Close()
		waitFor(t, func() bool { return bus.SubscriberCount() == 0 }, "détachement de l'abonné")
	}
}
