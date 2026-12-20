package audit

import (
	"encoding/json"
	"math"
	"strings"
	"testing"
	"time"
)

func boolPtr(v bool) *bool    { return &v }
func int64Ptr(v int64) *int64 { return &v }

// validInventory renvoie un cluster sans écart d'audit : aucun des quatre contrôles ne doit échouer.
func validInventory() Inventory {
	return Inventory{
		Namespaces: []string{"default"},
		Deployments: []Deployment{{
			Namespace: "default", Name: "web", Replicas: 1, ReadyReplicas: 1,
		}},
		Pods: []Pod{{
			Namespace:       "default",
			Name:            "web-1",
			Phase:           "Running",
			SecurityContext: SecurityContext{RunAsNonRoot: boolPtr(true), RunAsUser: int64Ptr(1000)},
			Containers: []Container{{
				Name:  "app",
				Image: "harbor.devzone.internal/app/web:1.2.3",
				Resources: Resources{Limits: ResourceLimits{
					CPU: "500m", Memory: "256Mi",
				}},
			}},
		}},
		Ingresses: []Ingress{{
			Namespace: "default", Name: "web", TLSHosts: []string{"web.devzone.internal"},
		}},
		Metrics: []Metric{{
			Name: "cpu", Scope: "pod", Subject: "default/web-1", Unit: "cores", Value: 0.25,
		}},
		Events: []EventRecord{{
			Time:   time.Date(2026, 12, 20, 11, 0, 0, 0, time.UTC),
			Source: "kubelet", Kind: "Normal", Severity: "info", Subject: "default/web-1", Message: "Pulled image",
		}},
	}
}

func TestValidateInventory(t *testing.T) {
	if err := ValidateInventory(validInventory()); err != nil {
		t.Fatalf("inventaire valide refusé : %v", err)
	}

	tests := []struct {
		name   string
		mutate func(*Inventory)
	}{
		{"trop de namespaces", func(inv *Inventory) { inv.Namespaces = make([]string, maxInventoryNamespaces+1) }},
		{"trop de pods", func(inv *Inventory) { inv.Pods = make([]Pod, maxInventoryPods+1) }},
		{"nom vide", func(inv *Inventory) { inv.Pods[0].Name = "" }},
		{"nom trop long", func(inv *Inventory) { inv.Deployments[0].Name = strings.Repeat("a", maxInventoryFieldLen+1) }},
		{"image trop longue", func(inv *Inventory) { inv.Pods[0].Containers[0].Image = strings.Repeat("a", maxInventoryImageLen+1) }},
		{"limit trop longue", func(inv *Inventory) {
			inv.Pods[0].Containers[0].Resources.Limits.CPU = strings.Repeat("a", maxInventoryLimitLen+1)
		}},
		{"replicas négatifs", func(inv *Inventory) { inv.Deployments[0].Replicas = -1 }},
		{"uid négatif", func(inv *Inventory) { inv.Pods[0].SecurityContext.RunAsUser = int64Ptr(-1) }},
		{"métrique NaN", func(inv *Inventory) { inv.Metrics[0].Value = math.NaN() }},
		{"hôte TLS trop long", func(inv *Inventory) {
			inv.Ingresses[0].TLSHosts = []string{strings.Repeat("a", maxInventoryTLSHostLen+1)}
		}},
		{"message événement trop long", func(inv *Inventory) { inv.Events[0].Message = strings.Repeat("a", maxInventoryEventTextLen+1) }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			inv := validInventory()
			tt.mutate(&inv)
			if err := ValidateInventory(inv); err != ErrInvalidInventory {
				t.Fatalf("erreur %v, attendu ErrInvalidInventory", err)
			}
		})
	}

	// Trop de conteneurs au total, répartis dans des pods sous les bornes individuelles.
	inv := validInventory()
	template := inv.Pods[0]
	inv.Pods = make([]Pod, maxInventoryPods)
	for i := range inv.Pods {
		inv.Pods[i] = template
		inv.Pods[i].Name = "web"
		inv.Pods[i].Namespace = "default"
		containers := make([]Container, 5)
		for j := range containers {
			containers[j] = template.Containers[0]
		}
		inv.Pods[i].Containers = containers
	}
	if err := ValidateInventory(inv); err != ErrInvalidInventory {
		t.Fatalf("plus de %d conteneurs : %v, attendu ErrInvalidInventory", maxInventoryContainers, err)
	}
}

func TestEvaluateCleanInventory(t *testing.T) {
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	report := Evaluate("cluster-1", validInventory(), now)
	if report.ClusterID != "cluster-1" || !report.GeneratedAt.Equal(now) {
		t.Fatalf("en-tête du rapport inattendu : %+v", report)
	}
	if len(report.Checks) != 4 {
		t.Fatalf("%d contrôles, attendu 4", len(report.Checks))
	}
	wantIDs := []string{CheckImageWithoutTag, CheckContainerRoot, CheckMissingResourceLimits, CheckIngressWithoutTLS}
	for i, want := range wantIDs {
		c := report.Checks[i]
		if c.ID != want || !c.OK || c.Findings == nil || len(c.Findings) != 0 {
			t.Errorf("contrôle %d : %+v, attendu %s OK sans constat", i, c, want)
		}
	}
	raw, err := json.Marshal(report)
	if err != nil {
		t.Fatalf("sérialisation : %v", err)
	}
	if strings.Contains(string(raw), `"findings":null`) {
		t.Fatalf("findings null dans le JSON : %s", raw)
	}
}

func TestEvaluateFindings(t *testing.T) {
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	inv := validInventory()
	inv.Pods = []Pod{{
		Namespace: "default",
		Name:      "web-1",
		Phase:     "Running",
		Containers: []Container{
			{
				Name:  "no-tag",
				Image: "localhost:5000/app",
				// sans contexte : root par défaut, limites absentes
			},
			{
				Name:  "digest-root",
				Image: "harbor.devzone.internal/app/web@sha256:abcdef",
				SecurityContext: SecurityContext{
					RunAsNonRoot: boolPtr(false),
					RunAsUser:    int64Ptr(0),
				},
				Resources: Resources{Limits: ResourceLimits{CPU: "100m", Memory: "128Mi"}},
			},
			{
				Name:  "cpu-only",
				Image: "harbor.devzone.internal/app/web:2.0.0",
				SecurityContext: SecurityContext{
					RunAsNonRoot: boolPtr(true),
					RunAsUser:    int64Ptr(1000),
				},
				Resources: Resources{Limits: ResourceLimits{CPU: "100m"}},
			},
			{
				Name:  "pod-defaults-override",
				Image: "harbor.devzone.internal/app/web",
				SecurityContext: SecurityContext{
					RunAsNonRoot: boolPtr(true),
				},
				Resources: Resources{Limits: ResourceLimits{CPU: "100m", Memory: "128Mi"}},
			},
		},
	}, {
		Namespace: "default",
		Name:      "inherits-pod",
		SecurityContext: SecurityContext{
			RunAsUser: int64Ptr(1000),
		},
		Containers: []Container{{
			Name:  "app",
			Image: "harbor.devzone.internal/app/web:1.0.0",
			Resources: Resources{Limits: ResourceLimits{
				CPU: "100m", Memory: "128Mi",
			}},
		}},
	}}
	inv.Ingresses = []Ingress{
		{Namespace: "default", Name: "web", TLSHosts: []string{"web.devzone.internal"}},
		{Namespace: "default", Name: "legacy"},
	}

	report := Evaluate("cluster-1", inv, now)
	got := map[string]Check{}
	for _, c := range report.Checks {
		got[c.ID] = c
	}
	// Images sans tag : localhost:5000/app (sans tag) et pod-defaults-override/app/web.
	if c := got[CheckImageWithoutTag]; c.OK || len(c.Findings) != 2 {
		t.Errorf("image-without-tag : %+v", c)
	}
	// Root : no-tag (défaut), digest-root (uid 0), pod-defaults-override (Pod runAsUser 1000 mais conteneur runAsNonRoot=true -> non root?).
	// pod-defaults-override hérite bien de l'uid 1000 du Pod et demande runAsNonRoot=true : il n'est pas root.
	// inherits-pod hérite de runAsUser 1000 : non root. cpu-only et inherits-pod non root.
	if c := got[CheckContainerRoot]; c.OK || len(c.Findings) != 2 {
		t.Errorf("container-root : %+v", c)
	}
	// Limites absentes : no-tag (cpu et mémoire) et cpu-only (mémoire).
	if c := got[CheckMissingResourceLimits]; c.OK || len(c.Findings) != 2 {
		t.Errorf("missing-resource-limits : %+v", c)
	}
	if c := got[CheckIngressWithoutTLS]; c.OK || len(c.Findings) != 1 || c.Findings[0].Name != "legacy" {
		t.Errorf("ingress-without-tls : %+v", c)
	}
}

func TestRunsAsRoot(t *testing.T) {
	tests := []struct {
		name      string
		pod, cont SecurityContext
		wantRoot  bool
	}{
		{"aucun contexte", SecurityContext{}, SecurityContext{}, true},
		{"pod non root", SecurityContext{RunAsNonRoot: boolPtr(true)}, SecurityContext{}, false},
		{"pod uid positif", SecurityContext{RunAsUser: int64Ptr(1000)}, SecurityContext{}, false},
		{"pod non root écrasé par conteneur", SecurityContext{RunAsNonRoot: boolPtr(true)}, SecurityContext{RunAsNonRoot: boolPtr(false)}, true},
		{"uid zéro explicite prime", SecurityContext{RunAsNonRoot: boolPtr(true)}, SecurityContext{RunAsUser: int64Ptr(0)}, true},
		{"uid positif conteneur", SecurityContext{}, SecurityContext{RunAsUser: int64Ptr(1000)}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := runsAsRoot(tt.pod, tt.cont); got != tt.wantRoot {
				t.Fatalf("runsAsRoot = %v, attendu %v", got, tt.wantRoot)
			}
		})
	}
}
