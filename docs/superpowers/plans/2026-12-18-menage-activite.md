# Ménage de l'activité — plan d'implémentation

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** supprimer de l'activité ce qui est résolu depuis un délai réglable (7 jours par défaut, 0 = jamais), sans jamais supprimer une alerte ouverte.

**Architecture:** une fonction pure `events.Prune` décide quoi retirer ; une tâche de fond de la sentinelle l'applique au bus et à l'historique des réparations, puis sauvegarde. Le délai est un réglage de la sentinelle (`activity.retentionDays`, ConfigMap + `/api/settings`), éditable dans la page Configuration de devzone-sentinel-web. Le watcher publie la fin d'une alerte quand l'application est supprimée.

**Tech Stack:** Go (devzone-sentinel, client-go), Next.js/React/TypeScript + Vitest (devzone-sentinel-web).

**Spec:** `docs/superpowers/specs/2026-12-18-menage-activite-design.md`

## Global Constraints

- Délai par défaut 7 jours ; `0` = ne jamais supprimer ; bornes 0 à 3650 ; clé `activity.retentionDays` ; variable initiale `ACTIVITY_RETENTION_DAYS` (défaut 7) ; `ACTIVITY_PRUNE_INTERVAL` (défaut `1h`).
- Une alerte sans fin n'est jamais supprimée, quel que soit son âge.
- Paires : `app_unhealthy`→`app_recovered`, `saturation_start`→`saturation_end`, même `subject`.
- Pas de nouvelle route d'API ; pas de changement dans devzone-probes.
- Commentaires « Pourquoi » en français ; commits via `repowarden cc` (jamais `--no-verify`), sans signature d'agent.
- Branches : `feat/menage-activite` (devzone-sentinel, existe), `feat/reglage-activite` (devzone-sentinel-web, depuis `develop`).

## Review Focus

- Délai 0 : rien n'est retiré, même un événement vieux d'un an (test Tâche 1).
- Alerte rouverte après résolution (`unhealthy, recovered, unhealthy`) : la première paire part, la seconde alerte reste (Tâche 1).
- Fin sans alerte devant elle (début sorti du plafond de 1 000) : traitée comme isolée, retirée selon son âge (Tâche 1).
- Valeur de réglage invalide (`abc`, `-1`, `3651`) : 400 avec erreur de champ par l'API ; dans la ConfigMap, ignorée avec avertissement, valeur précédente gardée (Tâche 2).
- Utilisateur non superadmin sur la page Configuration : la section affiche le délai en lecture seule, sans bouton (Tâche 5).

---

### Task 1: `events.Prune` et `Bus.Prune`

**Files:**
- Create: `internal/events/prune.go`, `internal/events/prune_test.go`
- Modify: `internal/events/bus.go` (méthode `Prune`)

**Interfaces:**
- Produces: `func Prune(evs []Event, now time.Time, retention time.Duration) []Event` (renvoie les événements gardés, ordre conservé) ; `func (b *Bus) Prune(retention time.Duration) int` (nombre retiré, sous verrou, horloge `b.now`).

- [x] **Step 1: tests** dans `prune_test.go` (horloge fixe `now`, délai `7*24h`) :
  - `TestPrune_PaireResolueAncienne` : unhealthy(-10j), recovered(-8j) même sujet → `[]`.
  - `TestPrune_PaireResolueRecente` : unhealthy(-10j), recovered(-2j) → les deux gardés.
  - `TestPrune_AlerteOuverteJamaisRetiree` : unhealthy(-400j) seul → gardé.
  - `TestPrune_AlerteRouverte` : unhealthy(-20j), recovered(-15j), unhealthy(-12j) → seul le dernier gardé.
  - `TestPrune_SujetsIndependants` : unhealthy A(-10j), recovered B(-8j) → A gardé (ouvert), B retiré (fin isolée ancienne).
  - `TestPrune_IsolesSelonAge` : info(-8j) retiré, deployment(-1j) gardé, repair(-30j) retiré.
  - `TestPrune_SaturationPaire` : saturation_start(-9j), saturation_end(-8j) → `[]`.
  - `TestPrune_DelaiZero` : délai 0 → entrée renvoyée telle quelle.
  - `TestBusPrune` : bus avec 3 événements dont 2 à retirer → `Prune` renvoie 2, `Recent(10)` n'a plus que le 3e, `SubscribeFrom(lastID)` continue de fonctionner (IDs inchangés).
- [x] **Step 2:** `go test ./internal/events/ -run Prune -count=1` → échec (fonction absente).
- [x] **Step 3:** implémenter. Algorithme (ordre chronologique) : pour chaque événement, si c'est un début de paire, l'ajouter à la liste ouverte de `(début, sujet)` ; si c'est une fin et qu'une liste ouverte existe, la paire = ces débuts + la fin, retirée si `now - fin.Time > retention`, puis vider la liste ; sinon (fin seule ou genre isolé) retirer si `now - e.Time > retention`. Les débuts restés ouverts sont gardés. Délai `<= 0` → copie inchangée.
- [x] **Step 4:** `go test ./internal/events/ -count=1 -race` → OK.
- [x] **Step 5:** `repowarden cc -m "retirer les activités résolues après un délai" --type feat --scope events`

### Task 2: réglage `activity.retentionDays`

**Files:**
- Modify: `internal/config/config.go` (+ test), `internal/settings/settings.go`, `validate.go` (+ test), `service.go` (View), `internal/api/settings.go` (patch) (+ tests existants de `internal/api`)

**Interfaces:**
- Produces: `config.Config.ActivityRetentionDays int` (défaut 7), `config.Config.ActivityPruneInterval time.Duration` (défaut 1h) ; `settings.KeyActivityRetention = "activity.retentionDays"` (ajoutée à `Keys`) ; `settings.Settings.Activity.RetentionDays int` ; JSON `GET/PUT /api/settings` : `"activity": {"retentionDays": 7}`.

- [x] **Step 1: tests** : `config` lit `ACTIVITY_RETENTION_DAYS=30` → 30, absent → 7, `ACTIVITY_PRUNE_INTERVAL=15m` → 15m ; `ValidateValues({"activity.retentionDays": v})` : `"0"`, `"7"`, `"3650"` valides ; `"abc"`, `"-1"`, `"3651"` → message « nombre de jours attendu, de 0 (jamais) à 3650 » ; `applyConfigMap` avec `"abc"` garde la valeur précédente ; `PUT /api/settings {"activity":{"retentionDays":30}}` (superadmin) → 200 et `GET` renvoie 30 ; `{"activity":{"retentionDays":-1}}` → 400 avec le champ `activity.retentionDays`.
- [x] **Step 2:** `go test ./internal/config/ ./internal/settings/ ./internal/api/ -count=1` → échecs attendus.
- [x] **Step 3:** implémenter : `FromEnv` pose `Activity.RetentionDays = cfg.ActivityRetentionDays` ; `set()` convertit avec `strconv.Atoi` ; patch API `activityPatch{RetentionDays *int}` converti en chaîne dans `values()`.
- [x] **Step 4:** tests → OK ; `go vet ./...`.
- [x] **Step 5:** `repowarden cc -m "réglage du délai de conservation de l'activité" --type feat --scope settings`

### Task 3: clore l'alerte d'une application supprimée

**Files:**
- Modify: `internal/watch/store.go` (`Delete`), `internal/watch/watcher.go` (DeleteFunc des trois informers) (+ tests)

**Interfaces:**
- Produces: `func (s *Store) Delete(key AppKey) (AppState, bool)`.

- [x] **Step 1: tests** : suppression d'un Deployment en erreur → un événement `app_recovered`, sévérité info, message « Deployment supprimé », sujet `ns/nom`, et la clé absente du magasin ; suppression d'une application saine → aucun événement, clé retirée ; `cache.DeletedFinalStateUnknown{Obj: dep}` traité comme une suppression.
- [x] **Step 2:** `go test ./internal/watch/ -count=1` → échec.
- [x] **Step 3:** implémenter `onDelete(obj)` commun (déballer le tombstone, calculer la clé comme les fonctions `evaluate*`), brancher sur les trois `DeleteFunc` à la place de `onDeployment/onStatefulSet/onDaemonSet`.
- [x] **Step 4:** `go test ./internal/watch/ -count=1 -race` → OK.
- [x] **Step 5:** `repowarden cc -m "clore l'alerte d'une application supprimée" --type fix --scope watch`

### Task 4: tâche de fond, historique, documentation

**Files:**
- Create: `internal/activity/pruner.go`, `internal/activity/pruner_test.go` (paquet à part : `repair` importe déjà `events`)
- Modify: `internal/repair/history.go` (`Prune`) (+ test), `cmd/sentinel/main.go`, `README.md`, `docs/api.md`

**Interfaces:**
- Consumes: `Bus.Prune` (Tâche 1), `Settings.Activity.RetentionDays` (Tâche 2).
- Produces: `func (h *History) Prune(retention time.Duration, now time.Time) int` ; dans `internal/activity` :
  `func NewPruner(bus *events.Bus, history *repair.History, retentionDays func() int, interval time.Duration, save func() error, logger *slog.Logger) *Pruner`,
  `func (p *Pruner) Once() int` (événements retirés ; élague aussi l'historique ; appelle `save` si > 0),
  `func (p *Pruner) Run(ctx context.Context)` (un passage au démarrage, puis à chaque intervalle).

- [x] **Step 1: tests** : `History.Prune` retire les entrées plus vieilles que le délai, délai 0 → rien ; `Pruner.Once` avec `retentionDays` renvoyant 7 → retire et appelle `save` une fois ; renvoyant 0 → ne retire rien et n'appelle pas `save` ; une erreur de `save` est journalisée sans paniquer.
- [x] **Step 2:** `go test ./internal/activity/ ./internal/repair/ -count=1` → échec.
- [x] **Step 3:** implémenter ; log INFO « activité : %d événements résolus retirés » quand n > 0. Dans `main.go` : `retentionDays` lit `settingsStore.Snapshot().Settings.Activity.RetentionDays`, `save` = `eventsPersister.Save`, intervalle `cfg.ActivityPruneInterval` ; `go pruner.Run(ctx)` à côté des autres `Run`.
- [x] **Step 4:** `go test ./... -count=1 -race` ; `go vet ./...` → OK. README : lignes `ACTIVITY_RETENTION_DAYS`, `ACTIVITY_PRUNE_INTERVAL` dans le tableau des variables ; `docs/api.md` : champ `activity.retentionDays` de `/api/settings`, et note sur `/api/events` (résolus au-delà du délai non servis).
- [x] **Step 5:** `repowarden cc -m "ménage périodique de l'activité" --type feat --scope events`

### Task 5: section « Activité » de la page Configuration (devzone-sentinel-web)

**Files:**
- Create: `src/services/settings.service.ts` (+ test), `src/components/configuration/ActivitySettingsSection.tsx` (+ test)
- Modify: `src/components/configuration/index.ts`, `src/app/configuration/ConfigurationView.tsx`, `src/app/configuration/page.test.tsx`, `src/models/index.ts`

**Interfaces:**
- Consumes: `GET /api/settings` → `{activity: {retentionDays: number}, …}` ; `PUT /api/settings` body `{activity: {retentionDays: number}}` → 200, 400 `{fields: [{field, message}]}`, 403.
- Produces: `getActivityRetention(): Promise<number>`, `updateActivityRetention(days: number): Promise<void>` (lève une erreur portant les erreurs de champ) ; composant `ActivitySettingsSection` (props : `retentionDays: number`, `canEdit: boolean`, `onSave(days: number): Promise<void>`).

- [x] **Step 1: tests** (calqués sur `clusters.service.test.ts` et `ClustersTable.test.tsx`) : le service appelle les bonnes routes ; la section affiche « 7 jours » ; cocher « Ne jamais supprimer » envoie 0 et désactive le champ ; saisir 30 puis Enregistrer appelle `onSave(30)` ; erreur 400 affichée sous le champ ; `canEdit=false` → texte seul, pas de bouton ; texte d'aide « Une alerte encore ouverte n'est jamais supprimée. » présent.
- [x] **Step 2:** `npm test -- --run src/services/settings.service.test.ts src/components/configuration` → échecs.
- [x] **Step 3:** implémenter ; `canEdit` = la lecture de `GET /api/settings` a réussi (403 → section en lecture seule avec la valeur inconnue masquée, message « Réservé aux administrateurs »). Champ numérique 1–3650, bornes vérifiées côté client avant l'envoi.
- [x] **Step 4:** `npm run -s test && npm run -s lint && npm run -s typecheck && npm run -s format:check` → OK.
- [x] **Step 5:** `repowarden cc -m "régler la conservation de l'activité" --type feat --scope configuration`

### Task 6: vérification et livraison

- [x] `go test ./... -race -count=1`, `go vet ./...` (sentinel) ; suite web complète (Tâche 5 Step 4).
- [x] Pousser `feat/menage-activite` et `feat/reglage-activite` sur GitHub (référence, CI gratuite) ; PR vers `develop` sans signature d'agent dans la description.
