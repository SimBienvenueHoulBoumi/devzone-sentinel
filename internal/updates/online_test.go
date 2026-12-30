package updates

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/runtime"
)

func online(t *testing.T, h http.HandlerFunc) *Online {
	t.Helper()
	srv := httptest.NewTLSServer(h)
	t.Cleanup(srv.Close)
	o := NewOnline(srv.URL, slog.New(slog.DiscardHandler))
	o.client.Transport = srv.Client().Transport
	return o
}

const published = `{"agent":"v0.38.0","sentinel":"v0.33.0","web":"v0.45.0"}`

func TestFetchAcceptsOnlyACompleteSetOfVersions(t *testing.T) {
	for name, c := range map[string]struct {
		status int
		body   string
		ok     bool
	}{
		"complete":    {200, published, true},
		"incomplete":  {200, `{"agent":"v0.38.0","sentinel":"v0.33.0"}`, false},
		"not version": {200, `{"agent":"v0.38.0","sentinel":"latest","web":"v0.45.0"}`, false},
		"image name":  {200, `{"agent":"v0.38.0","sentinel":"v0.33.0@sha256:0","web":"v0.45.0"}`, false},
		"page":        {200, `<html>`, false},
		"missing":     {404, published, false},
	} {
		got, err := online(t, func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("User-Agent") != "devzone" || r.URL.RawQuery != "" {
				t.Errorf("%s: the request says more than needed: %v %v", name, r.Header, r.URL)
			}
			w.WriteHeader(c.status)
			_, _ = w.Write([]byte(c.body))
		}).fetch(context.Background())
		if (err == nil) != c.ok || (c.ok && got[KeyAgent] != "v0.38.0") {
			t.Errorf("%s: %v, %v", name, got, err)
		}
	}
}

func TestFetchRefusesARedirectOutsideHTTPS(t *testing.T) {
	plain := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(published)) }))
	defer plain.Close()
	o := online(t, func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, plain.URL, http.StatusFound) })
	if _, err := o.fetch(context.Background()); err == nil {
		t.Error("versions accepted over plain http")
	}
}

// Why: one failed read must not hide an update already announced.
func TestAFailureKeepsTheLastVersions(t *testing.T) {
	var calls atomic.Int32
	o := online(t, func(w http.ResponseWriter, _ *http.Request) {
		if calls.Add(1) > 1 {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		_, _ = w.Write([]byte(published))
	})
	o.every, o.retry = time.Millisecond, time.Millisecond
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { o.Run(ctx); close(done) }()
	for deadline := time.Now().Add(5 * time.Second); calls.Load() < 4 && time.Now().Before(deadline); {
		time.Sleep(time.Millisecond)
	}
	cancel()
	<-done
	if calls.Load() < 4 || o.Latest()[KeySentinel] != "v0.33.0" {
		t.Errorf("%d calls, latest %v", calls.Load(), o.Latest())
	}
}

func TestStatusUsesOneWholeSet(t *testing.T) {
	set := func(agent, sentinel, web string) map[string]string {
		return map[string]string{KeyAgent: agent, KeySentinel: sentinel, KeyWeb: web}
	}
	for name, c := range map[string]struct {
		installer, published map[string]string
		console, web         string
	}{
		"no installer":              {nil, set("v0.38.0", "v0.33.0", "v0.46.0"), "v0.33.0", "v0.46.0"},
		"nothing read yet":          {set("v0.37.0", "v0.32.0", "v0.45.0"), nil, "v0.32.0", "v0.45.0"},
		"published is newer":        {set("v0.37.0", "v0.32.0", "v0.45.0"), set("v0.38.0", "v0.33.0", "v0.45.0"), "v0.33.0", "v0.45.0"},
		"installer partly ahead":    {set("v0.37.0", "v0.34.0", "v0.45.0"), set("v0.38.0", "v0.33.0", "v0.46.0"), "v0.34.0", "v0.45.0"},
		"neither, nothing proposed": {nil, nil, "", ""},
	} {
		objs := []runtime.Object{deployment("sentinel", publicImages+"devzone-sentinel:v0.31.0"), deployment("sentinel-web", "ghcr.io/org/devzone-sentinel-web:v0.44.0")}
		if c.installer != nil {
			objs = append(objs, release(c.installer))
		}
		s, _, _ := newService(t, objs, nil, nil)
		o := NewOnline("", nil)
		o.latest = c.published
		st, err := s.WithOnline(o).Status(context.Background())
		if err != nil || st.Console.Available != c.console || st.Web.Available != c.web || st.Available != (c.console != "") {
			t.Errorf("%s: %+v, %v", name, st, err)
		}
	}
}

// Why: the registry of an organization holds only what its bundle brought; a published version would not start.
func TestAPrivateRegistryFollowsItsInstallerOnly(t *testing.T) {
	s, _, _ := newService(t, []runtime.Object{deployment("sentinel", "registry.corp:5000/devzone/simbienvenuehoulboumi/devzone-sentinel:v0.31.0")}, nil, nil)
	o := NewOnline("", nil)
	o.latest = map[string]string{KeyAgent: "v0.38.0", KeySentinel: "v0.33.0", KeyWeb: "v0.46.0"}
	if st, err := s.WithOnline(o).Status(context.Background()); err != nil || st.Available {
		t.Errorf("%+v, %v", st, err)
	}
}
