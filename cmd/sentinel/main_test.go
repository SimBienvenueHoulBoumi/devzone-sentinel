package main

import "testing"

func TestIdentityNamespace(t *testing.T) {
	for raw, want := range map[string]string{
		"http://zitadel.zitadel.svc.cluster.local:8080": "zitadel",
		"http://zitadel.identity.svc":                   "identity",
		"https://auth.example.org":                      "",
		"":                                              "",
		"::":                                            "",
	} {
		if got := identityNamespace(raw); got != want {
			t.Errorf("%q: %q, want %q", raw, got, want)
		}
	}
}
