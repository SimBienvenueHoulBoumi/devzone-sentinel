package clusters

import (
	"net/url"
	"regexp"
	"slices"
	"time"

	"github.com/SimBienvenueHoulBoumi/devzone-sentinel/internal/events"
)

// Bornes de l'état du socle, alignées sur le catalogue de l'agent (devzone-agent #29).
const (
	maxBaseModules = 32
	maxBaseError   = 512
	// maxModuleMessage : cause d'un module (200 caractères côté agent, accentués compris).
	maxModuleMessage = 1024
)

// Phases du bootstrap rapportées par l'agent.
var validPhases = map[string]bool{"": true, "installing": true, "applying": true, "done": true, "failed": true}

// Base est l'état du socle devzone rapporté dans chaque battement (#102) : opt-in du propriétaire
// du cluster, phase du bootstrap et état de chaque module déployé par Argo CD.
type Base struct {
	Allowed bool           `json:"allowed"`
	Phase   string         `json:"phase,omitempty"`
	Error   string         `json:"error,omitempty"`
	Modules []ModuleStatus `json:"modules"`
	// Catalog : description de chaque module ; celle des agents plus anciens est complétée à la lecture (List).
	Catalog []Module `json:"catalog,omitempty"`
	// Domain : domaine des services en place, que plus aucune installation ne change ; vide pour un agent plus ancien.
	Domain string `json:"domain,omitempty"`
	// Memory : mémoire du cluster et gestion automatique ; absente, l'agent ne sait pas la gérer.
	Memory *Memory `json:"memory,omitempty"`
}

// Memory : mémoire utilisée et allouable du cluster, en octets (absentes sans mesure), et gestion automatique : au-delà de
// Limit, en pour cent, l'agent endort plus tôt les services inutiles.
type Memory struct {
	Automatic bool  `json:"automatic"`
	Limit     int   `json:"limit"`
	Used      int64 `json:"used,omitempty"`
	Total     int64 `json:"total,omitempty"`
}

// SharesMemory : le module rend sa mémoire quand il ne sert pas ; lui et ses semblables se relaient. Pas encore installé, il
// suivra la gestion automatique.
func (b *Base) SharesMemory(m Module) bool {
	if b == nil {
		return false
	}
	for _, s := range b.Modules {
		if s.Name == m.Name {
			return s.CanSleep && (s.Asleep || (s.IdleAfter != nil && *s.IdleAfter > 0))
		}
	}
	return m.CanSleep && b.Memory != nil && b.Memory.Automatic
}

// ValidLimit : limite de mémoire que l'agent accepte, en pour cent.
func ValidLimit(percent int) bool { return percent >= 50 && percent <= 95 }

// ModuleStatus : synchronisation et santé de l'Application Argo CD d'un module.
type ModuleStatus struct {
	Name   string `json:"name"`
	Sync   string `json:"sync,omitempty"`
	Health string `json:"health,omitempty"`
	// Message : cause rapportée par l'agent pour un module qui n'est pas sain.
	Message string `json:"message,omitempty"`
	// URL : adresse publique du module (https, tirée de son Ingress par Argo CD) ; vide sans Ingress.
	URL string `json:"url,omitempty"`
	// Asleep : module en veille, arrêté à la demande d'un administrateur. CanSleep : il peut l'être.
	Asleep   bool `json:"asleep,omitempty"`
	CanSleep bool `json:"canSleep,omitempty"`
	// WakesOnVisit : en veille parce qu'il ne servait pas, une visite le réveille ; sinon, un administrateur le fait.
	WakesOnVisit bool `json:"wakesOnVisit,omitempty"`
	// Memory : mémoire utilisée, en octets. IdleSince : aucune activité vue depuis.
	Memory    int64      `json:"memory,omitempty"`
	IdleSince *time.Time `json:"idleSince,omitempty"`
	// IdleAfter : délai sans activité avant la veille, en secondes ; zéro, jamais ; absent, l'agent ne sait pas le faire.
	IdleAfter *int64 `json:"idleAfter,omitempty"`
	// Automatic : personne n'a réglé ce service, il suit la gestion automatique (Base.Memory).
	Automatic bool `json:"automatic,omitempty"`
	// Economy : mode économe choisi ; CanEconomize : le service en a un.
	Economy      bool `json:"economy,omitempty"`
	CanEconomize bool `json:"canEconomize,omitempty"`
	// Removing : module en cours de retrait, ou dont les données s'effacent. Erasable : ses données peuvent être effacées.
	Removing bool `json:"removing,omitempty"`
	Erasable bool `json:"erasable,omitempty"`
	// Attention : l'agent ne peut pas remettre seul ce module en état ; Message dit pourquoi.
	Attention bool `json:"attention,omitempty"`
	// Version : celle du service en place. Available : celle que l'agent peut installer, plus récente ; Security : elle
	// corrige une faille publiée. Previous : version à laquelle revenir. Absentes d'un agent plus ancien.
	Version   string `json:"version,omitempty"`
	Available string `json:"available,omitempty"`
	Security  bool   `json:"security,omitempty"`
	Previous  string `json:"previous,omitempty"`
	// Choices : versions essayées, installables par-dessus celle en place, de la plus récente à la plus ancienne.
	Choices []string `json:"choices,omitempty"`
	// Update : mise à jour en cours, ou en échec.
	Update *ModuleUpdate `json:"update,omitempty"`
}

// StepFailed : la dernière mise à jour du service a échoué ; toute autre étape avance encore.
const StepFailed = "failed"

// updateSteps : étapes d'une mise à jour rapportées par l'agent.
var updateSteps = map[string]bool{"stopping": true, "copying": true, "applying": true, "starting": true, StepFailed: true}

// ModuleUpdate : mise à jour d'un service (Back : retour à la version précédente), et pourquoi elle a échoué.
type ModuleUpdate struct {
	Step  string `json:"step"`
	Back  bool   `json:"back,omitempty"`
	From  string `json:"from,omitempty"`
	To    string `json:"to,omitempty"`
	Error string `json:"error,omitempty"`
}

// Moving : la mise à jour avance encore.
func (u *ModuleUpdate) Moving() bool { return u != nil && u.Step != StepFailed }

// versionRe : version choisie dans la console. Pourquoi strict : elle entre dans des paramètres signés.
var versionRe = regexp.MustCompile(`^\d{1,6}\.\d{1,6}(\.\d{1,6})?$`)

// ValidVersion : version de la forme X.Y.Z, ou X.Y comme PostgreSQL.
func ValidVersion(v string) bool { return versionRe.MatchString(v) }

// validUpdate borne les versions et la mise à jour d'un module.
func validUpdate(m ModuleStatus) bool {
	for _, v := range []string{m.Version, m.Available, m.Previous} {
		if len(v) > maxFieldLen {
			return false
		}
	}
	if len(m.Choices) > maxCatalogList || slices.ContainsFunc(m.Choices, func(v string) bool { return !ValidVersion(v) }) {
		return false
	}
	u := m.Update
	return u == nil || updateSteps[u.Step] && len(u.From) <= maxFieldLen && len(u.To) <= maxFieldLen && len(u.Error) <= maxModuleMessage
}

// maxModuleURL borne l'adresse d'un module, comme l'agent.
const maxModuleURL = 2048

// validModuleURL : vide, ou adresse https absolue avec un hôte, sans identifiants.
func validModuleURL(raw string) bool {
	if raw == "" {
		return true
	}
	if len(raw) > maxModuleURL {
		return false
	}
	u, err := url.Parse(raw)
	return err == nil && u.Scheme == "https" && u.Host != "" && u.User == nil
}

// validBase borne l'état du socle : phase inconnue, listes ou textes trop longs le rendent invalide.
func validBase(b *Base) bool {
	if b == nil {
		return true
	}
	if !validPhases[b.Phase] || len(b.Error) > maxBaseError || len(b.Domain) > maxFieldLen || len(b.Modules) > maxBaseModules || !validCatalog(b.Catalog) {
		return false
	}
	if m := b.Memory; m != nil && (!ValidLimit(m.Limit) || m.Used < 0 || m.Total < 0) {
		return false
	}
	for _, m := range b.Modules {
		if m.Name == "" || len(m.Name) > maxProfileName || len(m.Sync) > maxFieldLen || len(m.Health) > maxFieldLen ||
			len(m.Message) > maxModuleMessage || !validModuleURL(m.URL) || !validUpdate(m) ||
			m.Memory < 0 || (m.IdleAfter != nil && !ValidIdle(*m.IdleAfter)) {
			return false
		}
	}
	return true
}

// ValidIdle : délai avant la veille que l'agent accepte, en secondes ; zéro, jamais.
func ValidIdle(seconds int64) bool { return seconds == 0 || (seconds >= 15*60 && seconds <= 7*24*3600) }

// standbyEvents dit quand un service en veille automatique s'endort ou se réveille. st retient la dernière vue.
func standbyEvents(cluster string, st map[string]bool, b *Base) []events.Event {
	if b == nil {
		return nil
	}
	var out []events.Event
	for _, m := range b.Modules {
		last, seen := st[m.Name]
		st[m.Name] = m.Asleep
		if !seen || last == m.Asleep || m.IdleAfter == nil || *m.IdleAfter == 0 {
			continue
		}
		message := "awake again"
		if m.Asleep {
			message = "asleep: its memory is free"
		}
		out = append(out, events.Event{Source: events.SourceAgent, Kind: events.KindInfo, Severity: events.SeverityInfo,
			Subject: cluster + "/" + m.Name, Message: message})
	}
	return out
}

// serviceEvents ouvre une alerte pour chaque service que l'agent ne peut pas remettre en état seul, et la ferme quand
// il y parvient ou que le service est retiré. st retient les alertes déjà publiées pour ce cluster.
func serviceEvents(cluster string, st map[string]bool, b *Base) []events.Event {
	if b == nil {
		return nil
	}
	var out []events.Event
	now := map[string]bool{}
	for _, m := range b.Modules {
		if !m.Attention {
			continue
		}
		now[m.Name] = true
		if !st[m.Name] {
			st[m.Name] = true
			out = append(out, events.Event{Source: events.SourceAgent, Kind: events.KindAppUnhealthy,
				Severity: events.SeverityWarning, Subject: cluster + "/" + m.Name, Message: "service settings: " + m.Message})
		}
	}
	for name := range st {
		if !now[name] {
			delete(st, name)
			out = append(out, events.Event{Source: events.SourceAgent, Kind: events.KindAppRecovered,
				Severity: events.SeverityInfo, Subject: cluster + "/" + name, Message: "service settings back to normal"})
		}
	}
	return out
}

// updateEvents dit une fois comment s'est terminée la mise à jour de chaque service. st retient la dernière vue.
func updateEvents(cluster string, st map[string]ModuleUpdate, b *Base) []events.Event {
	if b == nil {
		return nil
	}
	var out []events.Event
	for _, m := range b.Modules {
		last, seen := st[m.Name]
		if m.Update != nil {
			st[m.Name] = *m.Update
		} else {
			delete(st, m.Name)
		}
		ev := events.Event{Source: events.SourceAgent, Kind: events.KindInfo, Subject: cluster + "/" + m.Name}
		switch {
		// Vue seulement en échec (console redémarrée) : elle est déjà ancienne, rien n'est répété.
		case !seen || !last.Moving() || m.Update.Moving():
			continue
		case m.Update == nil:
			ev.Severity, ev.Message = events.SeverityInfo, "now runs version "+last.To
		default:
			ev.Severity, ev.Message = events.SeverityWarning, "update to version "+m.Update.To+" failed: "+m.Update.Error
		}
		out = append(out, ev)
	}
	return out
}
