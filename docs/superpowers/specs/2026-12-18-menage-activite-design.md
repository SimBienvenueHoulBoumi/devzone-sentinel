# Ménage de l'activité : supprimer ce qui est résolu depuis 7 jours

## Pourquoi

La page Activité garde tout : les 1 000 derniers événements, persistés dans `METRICS_DIR/events.json`, sans
expiration. Voir des activités déjà résolues ne sert à rien. L'utilisateur veut qu'une activité résolue ou revenue à
la normale disparaisse après un délai d'une semaine ; une alerte encore ouverte reste.

## Approches

1. **Ménage intégré à la sentinelle** (retenu) : tâche de fond dans le processus, là où sont les données.
2. Sonde `activity` dans devzone-probes appelant une API de suppression : la règle « résolu » resterait dans la
   sentinelle (la sonde n'est qu'une minuterie) et le jeton des sondes pourrait effacer l'historique. Écartée.
3. Masquer dans l'interface seulement : les données restent servies par l'API. Écartée.

## Règles (décision utilisateur : délai 7 jours après résolution par défaut, réglable)

- **Paires** (même `subject`) : `app_unhealthy` → `app_recovered`, `saturation_start` → `saturation_end`.
  Une alerte est résolue par la première fin de même sujet qui la suit. L'alerte **et** sa fin sont supprimées
  quand la fin est plus vieille que le délai. Une alerte sans fin (encore ouverte) n'est jamais supprimée,
  quel que soit son âge.
- **Événements isolés** (`info`, `repair`, `deployment`, `settings`, et une fin sans alerte devant elle) : résolus
  par nature, supprimés quand ils ont plus que le délai (validé par l'utilisateur).
- **Application supprimée pendant qu'elle est en erreur** : la sentinelle publie `app_recovered` avec le message
  « <Kind> supprimé », ce qui clôt l'alerte (délai de 7 jours à partir de la suppression) ; l'application est
  retirée du magasin d'états. Aujourd'hui, la suppression n'émet rien et l'alerte reste ouverte pour toujours.
- Historique des réparations (`/api/history`, en mémoire) : mêmes 7 jours, appliqués à `Entries`.

## Conception

- `internal/events` : `func Prune(evs []Event, now time.Time, retention time.Duration) []Event` pure (testée),
  et `func (b *Bus) Prune(retention time.Duration) int` qui l'applique sous verrou et renvoie le nombre retiré.
  Les identifiants restent croissants : la reprise SSE par `Last-Event-ID` n'est pas affectée.
- Tâche de fond (`cmd/sentinel`) : au démarrage puis toutes les `ACTIVITY_PRUNE_INTERVAL`, `bus.Prune` puis
  sauvegarde du persisteur si quelque chose a été retiré ; un log INFO « activité : N événements résolus retirés ».
- **Réglable par l'utilisateur** (décision utilisateur : « on peut augmenter ou ne pas supprimer ») : nouveau
  réglage de la sentinelle, modifiable dans la page Configuration comme le mode de réparation, appliqué sans
  redémarrage. Clé de ConfigMap `activity.retentionDays` (dans `settings.Keys`), entier de jours : `0` = ne jamais
  supprimer, sinon 1 à 3650 ; défaut 7. Valeur initiale tant que la ConfigMap n'a pas la clé : variable
  `ACTIVITY_RETENTION_DAYS` (défaut 7). Validation dans `internal/settings/validate.go` (entier, bornes) ; exposé
  par `GET/PUT /api/settings` (`activity.retentionDays`). La tâche de fond relit le réglage à chaque passage.
- Interface (devzone-sentinel-web, page Configuration) : section « Activité » avec un champ « Conserver les
  activités résolues » : nombre de jours, ou case « Ne jamais supprimer » (= 0) ; texte d'aide : « Une alerte encore
  ouverte n'est jamais supprimée. »
- `ACTIVITY_PRUNE_INTERVAL` (défaut `1h`) : fréquence du ménage, variable d'environnement seulement.
- Documentation : README (variables), `docs/api.md` (réglage et événements résolus non servis au-delà du délai).
- `internal/watch` : sur suppression (DeleteFunc, y compris `cache.DeletedFinalStateUnknown`), si l'état connu
  était en erreur, publier la fin ; dans tous les cas retirer la clé du magasin.

## Hors champ

- Pas de nouvelle route d'API (le réglage passe par `/api/settings`), pas de changement dans devzone-probes ; un
  onglet déjà ouvert garde ses entrées jusqu'au rechargement.
- La capacité de 1 000 événements reste un plafond.

## Laissé au développeur

Noms internes, découpage des tests, format exact du log.
