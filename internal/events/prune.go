package events

import "time"

// pairEnd associe le genre qui ouvre une alerte au genre qui la clôt.
var pairEnd = map[Kind]Kind{
	KindAppUnhealthy:      KindAppRecovered,
	KindSaturationStart:   KindSaturationEnd,
	KindNodePressureStart: KindNodePressureEnd,
}

// pairStart est l'inverse de pairEnd : de la fin vers le début.
var pairStart = map[Kind]Kind{
	KindAppRecovered:    KindAppUnhealthy,
	KindSaturationEnd:   KindSaturationStart,
	KindNodePressureEnd: KindNodePressureStart,
}

// openKey identifie une alerte ouverte : son genre de début et son sujet.
type openKey struct {
	start   Kind
	subject string
}

// Prune renvoie les événements à garder, dans l'ordre reçu (chronologique).
// Pourquoi ces règles : une activité résolue ne sert plus après le délai, mais une alerte encore ouverte
// doit rester visible quel que soit son âge. Une alerte et sa fin partent ensemble, quand la fin a passé le délai ;
// un événement isolé (info, réparation, déploiement, réglage, fin sans début) part quand il a passé le délai.
// Un délai nul ou négatif désactive le ménage.
func Prune(evs []Event, now time.Time, retention time.Duration) []Event {
	out := make([]Event, 0, len(evs))
	if retention <= 0 {
		return append(out, evs...)
	}
	expired := func(t time.Time) bool { return now.Sub(t) > retention }
	drop := make([]bool, len(evs))
	// open garde, pour chaque alerte ouverte, les positions de ses débuts (plusieurs si l'alerte a été republiée).
	open := map[openKey][]int{}
	for i, e := range evs {
		if _, ok := pairEnd[e.Kind]; ok {
			k := openKey{e.Kind, e.Subject}
			open[k] = append(open[k], i)
			continue
		}
		if start, ok := pairStart[e.Kind]; ok {
			k := openKey{start, e.Subject}
			if starts := open[k]; len(starts) > 0 {
				delete(open, k)
				if expired(e.Time) {
					drop[i] = true
					for _, s := range starts {
						drop[s] = true
					}
				}
				continue
			}
		}
		drop[i] = expired(e.Time)
	}
	for i, e := range evs {
		if !drop[i] {
			out = append(out, e)
		}
	}
	return out
}

// Prune retire de l'anneau les activités résolues depuis plus que retention et renvoie leur nombre.
// Pourquoi garder les identifiants : un client qui reprend le flux avec Last-Event-ID ne doit rien recevoir en double.
func (b *Bus) Prune(retention time.Duration) int {
	b.mu.Lock()
	defer b.mu.Unlock()
	kept := Prune(b.ring, b.now(), retention)
	removed := len(b.ring) - len(kept)
	b.ring = kept
	return removed
}

// CloseOpen clôt par leur fin habituelle les alertes encore ouvertes et renvoie leur nombre. À appeler au démarrage,
// avant tout producteur.
// Pourquoi : l'état des pannes n'est gardé qu'en mémoire. Un problème réglé pendant l'arrêt de la console n'aurait
// jamais de fin ; un problème toujours présent est signalé de nouveau par les producteurs.
func (b *Bus) CloseOpen(message string) int {
	open := map[openKey]bool{}
	var order []openKey
	for _, e := range b.Snapshot() {
		if _, ok := pairEnd[e.Kind]; ok {
			if k := (openKey{e.Kind, e.Subject}); !open[k] {
				open[k] = true
				order = append(order, k)
			}
		} else if start, ok := pairStart[e.Kind]; ok {
			delete(open, openKey{start, e.Subject})
		}
	}
	closed := 0
	for _, k := range order {
		if open[k] {
			delete(open, k) // rouverte plus tard, une alerte figure deux fois dans order
			b.Publish(Event{Source: SourceSentinel, Kind: pairEnd[k.start], Severity: SeverityInfo, Subject: k.subject, Message: message})
			closed++
		}
	}
	return closed
}
