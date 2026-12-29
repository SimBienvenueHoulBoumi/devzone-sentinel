// Package alertmanager montre dans la console les alertes du module facultatif « monitoring ».
package alertmanager

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/SimBienvenueHoulBoumi/devzone-sentinel/internal/events"
)

const (
	// DefaultURL : service créé par l'opérateur Prometheus, au nom fixe quel que soit celui de l'installation.
	DefaultURL = "http://alertmanager-operated.monitoring.svc:9093"
	// source des alertes lues ici.
	source = "alertmanager"

	interval = time.Minute
	// absentPasses : passages sans service avant de le croire désinstallé. Pourquoi : pendant un redémarrage, le nom
	// de ce service ne désigne plus aucun pod et disparaît du DNS.
	absentPasses = 3
	maxAlerts    = 100
	maxBody      = 4 << 20
	subjectMax   = 200
	messageMax   = 1024
)

// errAbsent : le nom du service n'existe pas, le module n'est donc pas installé.
var errAbsent = errors.New("alertmanager not installed")

// Bus est ce que le lecteur attend du bus d'événements.
type Bus interface {
	Confirm(source string, kinds []events.Kind, open []events.Event, message string) (closed, opened int)
}

// Reader lit la liste complète des alertes en cours et y aligne celles de la console.
// Pourquoi lire plutôt que recevoir : une fin d'alerte perdue ne peut pas laisser une alerte affichée pour toujours.
type Reader struct {
	url    string
	client *http.Client
	bus    Bus
	logger *slog.Logger
	absent int
	failed bool
}

// New prépare le lecteur ; url est l'adresse d'Alertmanager.
func New(url string, bus Bus, logger *slog.Logger) *Reader {
	return &Reader{url: strings.TrimRight(url, "/"), client: &http.Client{Timeout: 10 * time.Second}, bus: bus, logger: logger}
}

// Run aligne les alertes toutes les minutes, jusqu'à la fin de ctx.
func (r *Reader) Run(ctx context.Context) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		r.pass(ctx)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// pass fait une lecture. Une panne ne change rien aux alertes affichées, et n'est journalisée qu'une fois.
func (r *Reader) pass(ctx context.Context) {
	open, err := r.read(ctx)
	switch {
	case ctx.Err() != nil:
		return
	case errors.Is(err, errAbsent):
		if r.absent++; r.absent < absentPasses {
			return
		}
		open = nil
	case err != nil:
		r.absent = 0
		if !r.failed {
			r.logger.Warn("monitoring alerts not read, retrying", "err", err)
		}
		r.failed = true
		return
	default:
		r.absent = 0
	}
	r.failed = false
	r.bus.Confirm(source, []events.Kind{events.KindAppUnhealthy}, open, "alert resolved")
}

// alert : champs utiles d'une alerte de l'API v2.
type alert struct {
	Labels      map[string]string `json:"labels"`
	Annotations map[string]string `json:"annotations"`
}

func (r *Reader) read(ctx context.Context) ([]events.Event, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, r.url+"/api/v2/alerts?active=true&silenced=false&inhibited=false&unprocessed=false", nil)
	if err != nil {
		return nil, err
	}
	resp, err := r.client.Do(req)
	if err != nil {
		var dns *net.DNSError
		if errors.As(err, &dns) && dns.IsNotFound {
			return nil, errAbsent
		}
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("status %d", resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxBody+1))
	if err != nil {
		return nil, err
	}
	// Une liste tronquée ferait clore des alertes encore en cours.
	if len(raw) > maxBody {
		return nil, errors.New("answer too large")
	}
	var alerts []alert
	if err := json.Unmarshal(raw, &alerts); err != nil {
		return nil, err
	}
	return toEvents(alerts), nil
}

// toEvents garde les alertes qui demandent une action, les critiques d'abord, une par sujet.
func toEvents(alerts []alert) []events.Event {
	bySubject := map[string]events.Event{}
	for _, a := range alerts {
		name, severity := a.Labels["alertname"], events.SeverityWarning
		switch a.Labels["severity"] {
		case "none", "info": // Watchdog et InfoInhibitor : toujours actives, par construction
			continue
		case "critical":
			severity = events.SeverityCritical
		}
		if name == "" {
			continue
		}
		e := events.Event{Kind: events.KindAppUnhealthy, Severity: severity,
			Subject: cut(strings.TrimSpace(name+" "+target(a.Labels)), subjectMax), Message: cut(text(a), messageMax)}
		if old, ok := bySubject[e.Subject]; !ok || rank(e) < rank(old) || (rank(e) == rank(old) && e.Message < old.Message) {
			bySubject[e.Subject] = e
		}
	}
	out := make([]events.Event, 0, len(bySubject))
	for _, e := range bySubject {
		out = append(out, e)
	}
	sort.Slice(out, func(i, j int) bool {
		if rank(out[i]) != rank(out[j]) {
			return rank(out[i]) < rank(out[j])
		}
		return out[i].Subject < out[j].Subject
	})
	return out[:min(len(out), maxAlerts)]
}

func rank(e events.Event) int {
	if e.Severity == events.SeverityCritical {
		return 0
	}
	return 1
}

// target nomme ce que vise l'alerte, du plus parlant au plus général.
func target(labels map[string]string) string {
	for _, k := range []string{"deployment", "statefulset", "daemonset", "job_name", "persistentvolumeclaim", "pod"} {
		if v := labels[k]; v != "" {
			return strings.TrimPrefix(labels["namespace"]+"/"+v, "/")
		}
	}
	for _, k := range []string{"node", "namespace", "instance"} {
		if v := labels[k]; v != "" {
			return v
		}
	}
	return ""
}

func text(a alert) string {
	for _, k := range []string{"summary", "description", "message"} {
		if v := strings.TrimSpace(a.Annotations[k]); v != "" {
			return v
		}
	}
	return a.Labels["alertname"]
}

func cut(s string, limit int) string {
	if r := []rune(s); len(r) > limit {
		return string(r[:limit-1]) + "…"
	}
	return s
}
