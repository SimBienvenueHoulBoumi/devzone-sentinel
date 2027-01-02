package api

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/SimBienvenueHoulBoumi/devzone-sentinel/internal/events"
)

const (
	// eventsDefaultLimit est le nombre d'événements renvoyés quand limit est absent.
	eventsDefaultLimit = 100
	// eventsMaxLimit borne la réponse de GET /api/events.
	eventsMaxLimit = 1000
	// probeBodyLimit borne le corps de POST /api/events : un événement de sonde tient largement dans 4 Kio.
	probeBodyLimit = 4 << 10
	// probeOpenLimit et probeOpenMax bornent la liste des alertes ouvertes d'une sonde.
	probeOpenLimit = 128 << 10
	probeOpenMax   = 100
	// probeRatePerMinute est le débit maximal de POST /api/events, toutes sondes confondues.
	probeRatePerMinute = 60
	// probeSubjectMax et probeMessageMax bornent les textes d'un événement de sonde, en caractères.
	probeSubjectMax = 200
	probeMessageMax = 1024
	// sseHeartbeat est le commentaire envoyé quand le flux est silencieux : il garde la connexion ouverte à travers les proxys.
	sseHeartbeat = ": heartbeat\n\n"
	// sseDefaultHeartbeat est la période du battement de cœur si Heartbeat n'est pas renseigné.
	sseDefaultHeartbeat = 25 * time.Second
)

// probeNamePattern valide le nom d'une sonde. Il entre dans la source (« probe:<nom> ») : on le restreint pour
// qu'il reste lisible et ne porte ni espace ni caractère spécial.
var probeNamePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,62}$`)

// EventsBus est ce que l'API attend du bus d'événements (implémenté par events.Bus).
type EventsBus interface {
	Publish(e events.Event) events.Event
	Recent(limit int) []events.Event
	Confirm(source string, kinds []events.Kind, open []events.Event, message string) (closed, opened int)
	SubscribeFrom(lastID string) (replay []events.Event, ch <-chan events.Event, cancel func())
}

// probeEventInput est le corps de POST /api/events. Les champs inconnus (dont « source ») sont ignorés :
// la source est toujours fixée par le serveur à partir du nom de la sonde.
type probeEventInput struct {
	Probe    string          `json:"probe"`
	Kind     events.Kind     `json:"kind"`
	Severity events.Severity `json:"severity"`
	Subject  string          `json:"subject"`
	Message  string          `json:"message"`
	// Open, s'il est présent, remplace l'événement : liste complète des alertes que la sonde voit encore.
	Open *[]probeAlert `json:"open"`
}

// probeAlert est une alerte encore ouverte.
type probeAlert struct {
	Kind     events.Kind     `json:"kind"`
	Severity events.Severity `json:"severity"`
	Subject  string          `json:"subject"`
	Message  string          `json:"message"`
}

// handleEvents route /api/events : GET liste l'historique (superadmin), POST reçoit une sonde (jeton).
// Pourquoi une seule route : même chemin, deux méthodes, deux mécanismes d'accès distincts.
func (h *Handler) handleEvents(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		h.listEvents(w, r)
	case http.MethodPost:
		h.ingestEvent(w, r)
	default:
		w.Header().Set("Allow", "GET, POST")
		writeError(w, http.StatusMethodNotAllowed, "method_not_allowed")
	}
}

// listEvents renvoie les événements les plus récents d'abord. Réservé au superadmin, comme /api/history.
// Pourquoi un limit borné et non refusé : même règle que l'historique des réparations.
func (h *Handler) listEvents(w http.ResponseWriter, r *http.Request) {
	if !h.groups(r)["superadmin"] {
		writeError(w, http.StatusForbidden, "forbidden")
		return
	}
	sc, ok := h.scopeOf(w, r, true)
	if !ok {
		return
	}
	limit := eventsDefaultLimit
	if v := r.URL.Query().Get("limit"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			limit = min(n, eventsMaxLimit)
		}
	}
	// Un tableau vide doit sortir en "[]" et non en "null" : le frontend itère sur la liste.
	out := []events.Event{}
	if sc.bus != nil {
		out = sc.bus.Recent(limit)
	}
	writeJSON(w, http.StatusOK, out)
}

// handleEventsStream diffuse les événements en Server-Sent Events, réservé au superadmin.
// Pourquoi SSE et non WebSocket : le flux ne va que du serveur vers le navigateur, et SSE se reprend
// seul grâce à Last-Event-ID.
func (h *Handler) handleEventsStream(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", "GET")
		writeError(w, http.StatusMethodNotAllowed, "method_not_allowed")
		return
	}
	if !h.groups(r)["superadmin"] {
		writeError(w, http.StatusForbidden, "forbidden")
		return
	}
	sc, ok := h.scopeOf(w, r, true)
	if !ok {
		return
	}
	if sc.bus == nil {
		writeError(w, http.StatusServiceUnavailable, "unavailable")
		return
	}
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeError(w, http.StatusInternalServerError, "internal")
		return
	}

	// Le replay et l'inscription se font sous le même verrou du bus : aucun événement n'est perdu entre les deux.
	replay, ch, cancel := sc.bus.SubscribeFrom(r.Header.Get("Last-Event-ID"))
	// Pourquoi annuler ici : c'est le seul endroit où l'abonné est détaché, quelle que soit la sortie de la fonction.
	defer cancel()

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	// Pourquoi X-Accel-Buffering : nginx et Traefik bufferiseraient sinon le flux et retarderaient les événements.
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)

	// Chaque événement rejoué est poussé tout de suite : le client voit la reprise sans attendre la suite.
	for _, e := range replay {
		if err := writeSSE(w, e); err != nil {
			return
		}
		flusher.Flush()
	}
	// Flush même sans replay : les en-têtes partent ainsi dès l'ouverture du flux.
	flusher.Flush()

	heartbeat := h.Heartbeat
	if heartbeat <= 0 {
		heartbeat = sseDefaultHeartbeat
	}
	ticker := time.NewTicker(heartbeat)
	defer ticker.Stop()

	ctx := r.Context()
	for {
		select {
		case <-ctx.Done():
			// Client déconnecté : on sort, et le defer détache l'abonné.
			return
		case e, open := <-ch:
			if !open {
				// Le bus a coupé cet abonné (trop lent) : le client reprendra avec Last-Event-ID.
				return
			}
			if err := writeSSE(w, e); err != nil {
				return
			}
			flusher.Flush()
		case <-ticker.C:
			if _, err := io.WriteString(w, sseHeartbeat); err != nil {
				return
			}
			flusher.Flush()
		}
	}
}

// writeSSE écrit un événement au format SSE : une ligne « id: », puis « data: » avec le JSON sur une seule ligne.
// Pourquoi une ligne JSON : un saut de ligne dans les données couperait le champ en deux pour le client.
func writeSSE(w io.Writer, e events.Event) error {
	data, err := json.Marshal(e)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(w, "id: %s\ndata: %s\n\n", e.ID, data)
	return err
}

// ingestEvent reçoit un événement d'une sonde. Il est authentifié par jeton, pas par l'en-tête des groupes.
// Pourquoi l'ordre des contrôles : sans jeton configuré la route n'existe pas (404) ; l'authentification précède
// le débit pour qu'un inconnu ne consomme pas le quota des sondes légitimes ; le corps n'est lu qu'à la fin.
func (h *Handler) ingestEvent(w http.ResponseWriter, r *http.Request) {
	if h.eventsToken == "" || h.bus == nil {
		writeError(w, http.StatusNotFound, "not_found")
		return
	}
	if !h.probeAuthorized(r) {
		w.Header().Set("WWW-Authenticate", `Bearer realm="devzone-sentinel"`)
		writeError(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	if h.probeLimit != nil && !h.probeLimit.allow() {
		writeError(w, http.StatusTooManyRequests, "rate_limited")
		return
	}

	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, probeOpenLimit))
	if err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			writeError(w, http.StatusRequestEntityTooLarge, "payload_too_large")
			return
		}
		writeError(w, http.StatusBadRequest, "bad_request")
		return
	}
	var in probeEventInput
	if err := json.Unmarshal(raw, &in); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request")
		return
	}
	if in.Open != nil {
		h.confirmAlerts(w, in.Probe, *in.Open)
		return
	}
	if len(raw) > probeBodyLimit {
		writeError(w, http.StatusRequestEntityTooLarge, "payload_too_large")
		return
	}
	if err := validateProbeEvent(in); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request")
		return
	}

	stored := h.bus.Publish(events.Event{
		Source:   events.ProbeSource(in.Probe),
		Kind:     in.Kind,
		Severity: in.Severity,
		Subject:  in.Subject,
		Message:  in.Message,
	})
	writeJSON(w, http.StatusCreated, stored)
}

// confirmAlerts aligne les alertes d'une sonde sur celles qu'elle voit encore.
func (h *Handler) confirmAlerts(w http.ResponseWriter, probe string, alerts []probeAlert) {
	if len(alerts) > probeOpenMax || !probeNamePattern.MatchString(probe) {
		writeError(w, http.StatusBadRequest, "bad_request")
		return
	}
	open := make([]events.Event, 0, len(alerts))
	for _, a := range alerts {
		in := probeEventInput{Probe: probe, Kind: a.Kind, Severity: a.Severity, Subject: a.Subject, Message: a.Message}
		if !events.OpenKind(a.Kind) || a.Subject == "" || validateProbeEvent(in) != nil {
			writeError(w, http.StatusBadRequest, "bad_request")
			return
		}
		open = append(open, events.Event{Kind: a.Kind, Severity: a.Severity, Subject: a.Subject, Message: a.Message})
	}
	closed, opened := h.bus.Confirm(events.ProbeSource(probe), []events.Kind{events.KindAppUnhealthy, events.KindSaturationStart},
		open, "no longer seen by the probe")
	writeJSON(w, http.StatusOK, map[string]int{"closed": closed, "opened": opened})
}

// probeAuthorized vérifie le jeton « Bearer » de la sonde, en temps constant.
// Pourquoi comparer des empreintes : ConstantTimeCompare sort tout de suite si les longueurs diffèrent,
// ce qui révélerait la longueur du jeton ; des empreintes de taille fixe ferment cette fuite.
func (h *Handler) probeAuthorized(r *http.Request) bool {
	const scheme = "Bearer "
	auth := r.Header.Get("Authorization")
	if len(auth) <= len(scheme) || !strings.EqualFold(auth[:len(scheme)], scheme) {
		return false
	}
	got := sha256.Sum256([]byte(auth[len(scheme):]))
	want := sha256.Sum256([]byte(h.eventsToken))
	return subtle.ConstantTimeCompare(got[:], want[:]) == 1
}

// validateProbeEvent contrôle le corps d'une sonde. Toute valeur hors règle donne errBadParam (400).
// Pourquoi valider le genre et la gravité : une valeur inconnue casserait l'affichage du tableau de bord.
func validateProbeEvent(in probeEventInput) error {
	if !probeNamePattern.MatchString(in.Probe) {
		return errBadParam
	}
	if !events.ValidKind(in.Kind) || !events.ValidSeverity(in.Severity) {
		return errBadParam
	}
	if utf8.RuneCountInString(in.Subject) > probeSubjectMax {
		return errBadParam
	}
	if in.Message == "" || utf8.RuneCountInString(in.Message) > probeMessageMax {
		return errBadParam
	}
	return nil
}
