package kube

import (
	"errors"
	"testing"

	"k8s.io/client-go/rest"
)

func cfg(host string) func() (*rest.Config, error) {
	return func() (*rest.Config, error) { return &rest.Config{Host: host}, nil }
}

func fails(err error) func() (*rest.Config, error) {
	return func() (*rest.Config, error) { return nil, err }
}

func TestLoadInCluster(t *testing.T) {
	got, local, err := load(cfg("in"), cfg("local"))
	if err != nil || local || got.Host != "in" {
		t.Fatalf("got %v local=%v err=%v, want the in-cluster config", got, local, err)
	}
}

func TestLoadFallsBackToKubeconfig(t *testing.T) {
	got, local, err := load(fails(rest.ErrNotInCluster), cfg("local"))
	if err != nil || !local || got.Host != "local" {
		t.Fatalf("got %v local=%v err=%v, want the kubeconfig", got, local, err)
	}
}

func TestLoadNoFallbackInsideAPod(t *testing.T) {
	broken := errors.New("token unreadable")
	called := false
	_, _, err := load(fails(broken), func() (*rest.Config, error) { called = true; return &rest.Config{}, nil })
	if !errors.Is(err, broken) || called {
		t.Fatalf("err=%v kubeconfig read=%v, want the pod error and no fallback", err, called)
	}
}

func TestLoadNoKubeconfig(t *testing.T) {
	_, local, err := load(fails(rest.ErrNotInCluster), fails(errors.New("no file")))
	if err == nil || !local {
		t.Fatalf("err=%v local=%v, want an error outside a cluster", err, local)
	}
}

func TestDryRun(t *testing.T) {
	unset := func(string) (string, bool) { return "", false }
	set := func(string) (string, bool) { return "false", true }
	cases := []struct {
		name                     string
		configured, outOfCluster bool
		lookup                   func(string) (string, bool)
		want                     bool
	}{
		{"in cluster keeps the setting", false, false, unset, false},
		{"local defaults to dry run", false, true, unset, true},
		{"local with DRY_RUN set keeps it", false, true, set, false},
		{"configured dry run stays", true, false, unset, true},
	}
	for _, c := range cases {
		if got := DryRun(c.configured, c.outOfCluster, c.lookup); got != c.want {
			t.Errorf("%s: DryRun = %v, want %v", c.name, got, c.want)
		}
	}
}
