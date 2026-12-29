package events

// Confirm aligne les alertes ouvertes d'une source sur la liste complète de celles qu'elle voit encore : les autres sont
// closes, celles qui manquent sont rouvertes. Renvoie le nombre de clôtures et d'ouvertures ; sans écart, rien n'est publié.
// Pourquoi : une fin perdue, ou une cible qui n'est plus surveillée, laisserait une alerte affichée pour toujours.
// kinds limite l'examen à ces genres de début. Une alerte ouverte en dernier par une autre source n'est jamais close.
func (b *Bus) Confirm(source string, kinds []Kind, open []Event, message string) (closed, opened int) {
	watched := map[Kind]bool{}
	for _, k := range kinds {
		watched[k] = true
	}
	current := map[openKey]string{} // alerte ouverte -> source de son dernier début
	var order []openKey
	for _, e := range b.Snapshot() {
		if _, ok := pairEnd[e.Kind]; ok {
			k := openKey{e.Kind, e.Subject}
			current[k] = e.Source
			order = append(order, k)
		} else if start, ok := pairStart[e.Kind]; ok {
			delete(current, openKey{start, e.Subject})
		}
	}
	confirmed := map[openKey]bool{}
	for _, e := range open {
		k := openKey{e.Kind, e.Subject}
		if confirmed[k] || !watched[e.Kind] {
			continue
		}
		confirmed[k] = true
		if _, ok := current[k]; !ok {
			e.Source = source
			b.Publish(e)
			opened++
		}
	}
	for _, k := range order {
		if current[k] == source && watched[k.start] && !confirmed[k] {
			delete(current, k) // une alerte republiée figure plusieurs fois dans order
			b.Publish(Event{Source: source, Kind: pairEnd[k.start], Severity: SeverityInfo, Subject: k.subject, Message: message})
			closed++
		}
	}
	return closed, opened
}

// OpenKind reconnaît un genre qui ouvre une alerte et qu'une sonde peut confirmer.
func OpenKind(k Kind) bool { return k == KindAppUnhealthy || k == KindSaturationStart }
