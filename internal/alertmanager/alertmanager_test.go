package alertmanager

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/SimBienvenueHoulBoumi/devzone-sentinel/internal/events"
)

type fakeBus struct{ calls [][]events.Event }

func (b *fakeBus) Confirm(src string, _ []events.Kind, open []events.Event, _ string) (int, int) {
	if src != source {
		panic(src)
	}
	b.calls = append(b.calls, open)
	return 0, 0
}

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func quiet() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

func TestPassGivesTheConsoleTheAlertsThatNeedAnAction(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if q := r.URL.Query(); r.URL.Path != "/api/v2/alerts" || q.Get("silenced") != "false" || q.Get("inhibited") != "false" {
			t.Errorf("request %s", r.URL)
		}
		fmt.Fprint(w, `[
		 {"labels":{"alertname":"Watchdog","severity":"none"}},
		 {"labels":{"alertname":"KubePodCrashLooping","severity":"warning","namespace":"shop","pod":"api-1","container":"b"},"annotations":{"summary":"Pod is crash looping."}},
		 {"labels":{"alertname":"KubePodCrashLooping","severity":"warning","namespace":"shop","pod":"api-1","container":"a"},"annotations":{"summary":"Pod is crash looping."}},
		 {"labels":{"alertname":"NodeDiskFull","severity":"critical","instance":"10.0.0.1:9100"},"annotations":{"description":"Almost full."}}]`)
	}))
	defer srv.Close()
	bus := &fakeBus{}
	New(srv.URL+"/", bus, quiet()).pass(context.Background())
	if len(bus.calls) != 1 || len(bus.calls[0]) != 2 {
		t.Fatalf("calls = %+v", bus.calls)
	}
	first, second := bus.calls[0][0], bus.calls[0][1]
	if first.Subject != "NodeDiskFull 10.0.0.1:9100" || first.Severity != events.SeverityCritical || first.Message != "Almost full." {
		t.Errorf("first = %+v", first)
	}
	if second.Subject != "KubePodCrashLooping shop/api-1" || second.Severity != events.SeverityWarning || !events.OpenKind(second.Kind) {
		t.Errorf("second = %+v", second)
	}
}

// Pourquoi : une panne d'Alertmanager ne doit pas faire croire que tout est résolu.
func TestAFailureChangesNothing(t *testing.T) {
	for name, h := range map[string]http.HandlerFunc{
		"status":   func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusServiceUnavailable) },
		"not json": func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, "<html>") },
		"too large": func(w http.ResponseWriter, _ *http.Request) {
			fmt.Fprint(w, "[]"+strings.Repeat(" ", maxBody))
		},
	} {
		srv := httptest.NewServer(h)
		bus := &fakeBus{}
		r := New(srv.URL, bus, quiet())
		for range absentPasses + 1 {
			r.pass(context.Background())
		}
		srv.Close()
		if len(bus.calls) != 0 {
			t.Errorf("%s: calls = %v", name, bus.calls)
		}
	}
}

// Pourquoi : un redémarrage retire un instant le nom du DNS ; seule une absence durable vaut désinstallation.
func TestAlertsCloseOnlyWhenTheModuleIsReallyGone(t *testing.T) {
	bus := &fakeBus{}
	r := New(DefaultURL, bus, quiet())
	absent := true
	r.client.Transport = roundTrip(func(*http.Request) (*http.Response, error) {
		if absent {
			return nil, &net.DNSError{Err: "no such host", IsNotFound: true}
		}
		return nil, errors.New("connection refused")
	})
	for i := 1; i < absentPasses; i++ {
		r.pass(context.Background())
	}
	absent = false
	r.pass(context.Background())
	absent = true
	for i := 1; i < absentPasses; i++ {
		r.pass(context.Background())
	}
	if len(bus.calls) != 0 {
		t.Fatalf("closed too early: %v", bus.calls)
	}
	r.pass(context.Background())
	if len(bus.calls) != 1 || len(bus.calls[0]) != 0 {
		t.Errorf("calls = %v", bus.calls)
	}
}

func TestLongTextsAndListsAreCut(t *testing.T) {
	var many []alert
	for i := range maxAlerts + 5 {
		many = append(many, alert{Labels: map[string]string{"alertname": fmt.Sprintf("A%03d", i), "node": strings.Repeat("é", 300)},
			Annotations: map[string]string{"summary": strings.Repeat("x", 3000)}})
	}
	out := toEvents(many)
	if len(out) != maxAlerts || len([]rune(out[0].Subject)) != subjectMax || len([]rune(out[0].Message)) != messageMax {
		t.Errorf("%d alerts, subject %d, message %d", len(out), len([]rune(out[0].Subject)), len([]rune(out[0].Message)))
	}
}
