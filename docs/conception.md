# Conception de devzone-sentinel

## But

Phase 1 : voir l'état de toutes les applications du cluster et **redémarrer prudemment** celles qui restent en erreur,
avec un portail de liens qui remplace Homepage. Les phases suivantes (alertes, métriques, autres réparations) viendront
par tickets séparés.

## Surveillance

- Observe en continu (informers client-go) les `Deployment`, `StatefulSet`, `DaemonSet` de tous les namespaces, et
  leurs pods.
- Une application est **en erreur** si :
  - elle n'a pas toutes ses répliques prêtes depuis plus de `notReadyAfter` (défaut 10 min) ;
  - ou l'un de ses pods est en `CrashLoopBackOff` / `ImagePullBackOff` / `ErrImagePull`.
- État gardé en mémoire (pas de base) : application, namespace, état, depuis quand, dernières réparations.

## Réparation prudente

- **Incident** : de la première panne d'une cible à deux minutes de bonne santé. Un pod qui plante en boucle redevient
  sain quelques secondes à chaque relance : l'incident, lui, continue.
- **Cause et action** : plantage ou service pas prêt (redémarrage), module désynchronisé (resynchronisation), seules
  actions automatiques ; image introuvable de la console (version précédente), mémoire insuffisante de GitLab ou
  de la console (limite relevée), proposées à un superadmin. Ailleurs, et pour un disque presque plein, l'alerte
  seule : un module peut ne plus relire ses données avec une ancienne version, et le kubelet nettoie déjà les images.
- **Qui agit** : l'agent du cluster de la console, par instruction signée ; ce qu'il n'a pas installé (Traefik, Zitadel)
  est redémarré par la sentinelle, avec ses droits par namespace.
- **Résultat** lu sur le cluster : sans retour à la normale en 15 minutes, aucune autre action automatique pour cet
  incident, et une alerte.
- **Cluster qui ne répond plus** : les lectures sont bornées à 3 secondes. Dans le doute, l'agent est dit déconnecté et
  rien n'est réparé.
- **Service bloqué en silence** : les charges sont réévaluées toutes les 15 secondes, même sans événement de Kubernetes.
- **Panne générale** (nœud pas prêt, ou quatre pannes en cinq minutes) : une alerte, aucune action automatique. Zitadel
  en panne : lui seul est réparé.
- Redémarrage : `rollout restart` (annotation `kubectl.kubernetes.io/restartedAt` sur le gabarit de pods), jamais de
  suppression de pod forcée, jamais de modification de spec.
- Seulement si l'application est en erreur depuis plus de `repairAfter` (défaut 10 min).
- Plafond : **au plus 3 réparations par application par heure**. Au-delà : plus de réparation, l'application passe
  « abandonnée » (visible dans `/supervision`, événement Kubernetes) jusqu'à son retour à l'état sain.
- **Jamais réparé** :
  - namespaces `kube-system`, `kube-public`, `kube-node-lease`, `argocd`, celui de devzone-sentinel ;
  - bases de données : pods gérés par CloudNativePG (`cnpg.io/cluster`) et tout objet annoté comme base ;
  - toute application annotée `devzone.sentinel/repair: "false"` (désinscription) ;
  - `DaemonSet` (phase 1 : surveillés seulement).
- Chaque réparation : événement Kubernetes sur l'objet, entrée dans l'historique (horodatage, raison, résultat).
- Mode (réglage `repair.mode`) : `off` arrête tout, `dry-run` décide et journalise une fois par incident sans rien
  modifier, `active` répare. L'état des incidents est en mémoire : il repart à zéro au redémarrage de la sentinelle.

## Métriques

- **Collecte** (`internal/metrics`), toutes les `METRICS_INTERVAL` (30 s par défaut) :
  - nœuds : `GET /apis/metrics.k8s.io/v1beta1/nodes`, rapportés à l'allouable du nœud, en pourcentage et en valeur brute
    (millicores, octets) ;
  - pods : `GET /apis/metrics.k8s.io/v1beta1/pods`, agrégés par namespace et par application. Le nom d'application est le
    label `app.kubernetes.io/name`, sinon le propriétaire du pod (sans le hash de ReplicaSet), sinon le nom du pod.
    Une application est nommée `<namespace>/<application>` pour que deux « api » de namespaces différents restent distincts.
  - Le client Kubernetes est celui de `watch`. L'accès à Kubernetes passe par une interface (`KubeSource`) pour que la
    collecte soit testée avec un faux client.
  - Si metrics-server est absent, un seul avertissement est journalisé et les séries restent vides ; rien ne plante.
- **Stockage** : un tampon circulaire par série, dimensionné pour `METRICS_RETENTION` (24 h par défaut) à la cadence
  de collecte. La mémoire par série reste donc bornée.
- **Persistance** : instantané JSON `{"version":1,...}` écrit dans `METRICS_DIR` (fichier temporaire puis renommage,
  donc jamais de fichier tronqué) toutes les 5 min et à l'arrêt (SIGTERM). Au démarrage, rechargement en écartant les
  points plus anciens que la fenêtre. `METRICS_DIR` vide désactive la persistance.
- **Lecture** : `GET /api/metrics` (superadmin, voir `docs/api.md`). Les nœuds sont exposés en pourcentage ; les
  namespaces et applications en millicores (CPU) ou en octets (mémoire). Le rééchantillonnage se fait par moyenne.
- **Évolution** : la route ne dépend pas du stockage. Un backend Prometheus pourra remplacer le magasin en mémoire
  derrière la même interface de requête, sans changer le contrat JSON.
- **RBAC** : lecture seule (`get`, `list`) sur `metrics.k8s.io`, pour `nodes` et `pods`. Les manifestes sont dans le
  dépôt de déploiement, pas dans ce dépôt.

## Événements

Le tableau de bord affiche en direct ce qui se passe : saturations, pannes, réparations et retours à la normale,
y compris les alertes envoyées par les sondes de l'hôte.

- **Modèle** (`internal/events`) : `{id, time, source, kind, severity, subject, message}`. `source` vaut `sentinel`
  ou `probe:<nom>`. `kind` vaut `saturation_start`, `saturation_end`, `app_unhealthy`, `app_recovered`, `repair`
  ou `info`. `severity` vaut `info`, `warning` ou `critical`.
- **Bus** : un anneau des 1 000 derniers événements, plus une liste d'abonnés. Chaque abonné a une file bornée :
  un abonné trop lent est coupé au lieu de ralentir le producteur. Le replay (`Last-Event-ID`) et l'inscription se
  font sous le même verrou, donc sans trou ni doublon. Les identifiants sont croissants et reprennent après un
  redémarrage.
- **Persistance** : même mécanisme que les métriques. Instantané `events.json` `{"version":1,...}` dans `METRICS_DIR`,
  écrit de façon atomique toutes les 5 min et à l'arrêt, rechargé au démarrage avant les producteurs.

### Producteurs

- **`watch`** publie une transition, jamais un simple changement de raison : `app_unhealthy` quand une application
  passe en erreur (ou est vue pour la première fois en erreur), `app_recovered` quand elle se rétablit. La gravité
  vient de la raison : `NotReady` est un `warning` (un rollout peut le provoquer), `CrashLoopBackOff` et les échecs
  de pull sont `critical`. Les transitions sont calculées sous un verrou, car deux informers peuvent évaluer la
  même application.
- **`repair`** publie chaque action avec son résultat : `info` pour une action lancée, réussie ou simulée
  (`dry-run`), `warning` pour une proposition, un échec ou un abandon (quota atteint), `critical` pour une réparation
  sans effet ou une panne générale.
- **`saturation`** (`internal/saturation`) lit le magasin de métriques (#19). À chaque cycle de collecte, il regarde
  les nouvelles mesures CPU et mémoire des nœuds, en pourcentage de l'allouable. Quand une mesure dépasse
  `SATURATION_PERCENT` (90 % par défaut) pour la `SATURATION_SAMPLES`ᵉ fois de suite (3 par défaut), il publie
  `saturation_start` ; il publie `saturation_end` au premier retour sous le seuil. La mesure est comptée une seule
  fois, même si la fenêtre est relue. Les mesures d'avant le démarrage (rechargées du disque) sont ignorées.
  CPU et mémoire ont chacun leur compteur.

Les producteurs dépendent d'une interface (`events.Publisher`) : leurs tests utilisent un faux bus qui
enregistre les événements.

### Sécurité de `POST /api/events`

Les sondes passent par cette route. Elle n'utilise **pas** l'en-tête des groupes, réservé aux utilisateurs.

- **Jeton** : `Authorization: Bearer <EVENTS_TOKEN>`. La comparaison se fait en temps constant, sur des empreintes
  SHA-256 de taille fixe (sinon `ConstantTimeCompare` révélerait la longueur du jeton). Le jeton arrive par un
  secret du cluster. Il n'est jamais journalisé ; sentinel n'indique que si la route est active.
- **Route désactivée** : `EVENTS_TOKEN` vide, la route répond 404, comme si elle n'existait pas.
- **Ordre des contrôles** : 404 (route désactivée), puis 401 (jeton), puis 429 (débit), puis lecture du corps.
  Un inconnu ne consomme donc pas le quota des sondes légitimes.
- **Débit** : 60 requêtes par minute au total, avec un seau à jetons (une recharge par seconde). Le seau
  est global et non par adresse, car les sondes sont peu nombreuses et sur le même réseau.
- **Corps** : 4 Kio au plus (413 au-delà), champs validés (`kind`, `severity`, longueurs, nom de sonde). La source
  n'est jamais lue du corps : elle est forcée à `probe:<nom>`.
- **Limite connue** : le jeton est partagé par toutes les sondes. Il n'identifie donc pas une sonde en particulier ;
  seul le nom porté par le corps la distingue.

## Portail

L'interface utilisateur est une application Next.js dans le dépôt séparé `devzone-sentinel-web` (déploiement et
image propres, phase 2). Sentinel ne sert aucune page HTML : il expose uniquement une API JSON.

Routes de l'API (contrat dans `docs/api.md`) :

| Route | Droits | Contenu |
|---|---|---|
| `GET /healthz` | public | `ok` |
| `GET /api/me` | toujours autorisé | `{groups, canPortal, canSupervise}` |
| `GET /api/links` | `portal` ou `superadmin` | liste des liens de services (découverts depuis les Ingress, annotations `devzone.sentinel/name`, `devzone.sentinel/description`, `devzone.sentinel/group`) |
| `GET /api/apps` | `superadmin` | état des applications (état, depuis quand, réparations dans l'heure) |
| `GET /api/history?limit=` | `superadmin` | historique des réparations (du plus récent au plus ancien, défaut 100, max 500) |
| `GET /api/metrics` | `superadmin` | séries CPU et mémoire |
| `GET /api/events?limit=` | `superadmin` | événements récents (défaut 100, max 1000) |
| `GET /api/events/stream` | `superadmin` | flux SSE des événements, reprise par `Last-Event-ID` |
| `POST /api/events` | jeton `EVENTS_TOKEN` (sondes) | publication d'un événement par une sonde ; 404 si le jeton n'est pas configuré |

Toute autre route (y compris `/`) retourne `404 {"error":"not_found"}`. Les réponses sont en JSON,
`Content-Type: application/json`, dates en RFC 3339 UTC, champs en camelCase.

L'accès s'appuie sur l'en-tête de groupes transmis par le middleware SSO (`GROUPS_HEADER`, effacé à l'entrée,
même règle que Nexus) ; absent ou vide signifie aucun droit.

## Code

- Go, bibliothèque standard + client-go. Identifiants en anglais, commentaires en français (le pourquoi).
- Paquets : `cmd/sentinel` (main), `internal/watch` (état), `internal/repair` (décisions, plafonds, exclusions),
  `internal/api` (HTTP, API JSON), `internal/links` (découverte des liens Ingress), `internal/config` (réglages).
- Tests Go : décisions de réparation (seuils, plafond, exclusions, dry-run) sur des objets construits en test ;
  client-go `fake` pour le redémarrage ; `httptest` pour l'API et les droits d'accès.
- Réglages par variables d'environnement (posées par les manifestes) : `NOT_READY_AFTER`, `REPAIR_AFTER`,
  `REPAIR_MAX_PER_HOUR`, `DRY_RUN`, `LISTEN_ADDR`, `GROUPS_HEADER`, `METRICS_INTERVAL`, `METRICS_RETENTION`, `METRICS_DIR`, `SATURATION_PERCENT`, `SATURATION_SAMPLES`, `EVENTS_TOKEN`.

## Sécurité

- RBAC minimal : `get/list/watch` sur deployments, statefulsets, daemonsets, pods, ingresses, events ; `patch` sur
  deployments et statefulsets (redémarrage) ; `create` sur events. Rien d'autre.
- Image distroless, utilisateur non root, système de fichiers en lecture seule, aucun privilège.
- NetworkPolicy : entrée seulement depuis Traefik ; sortie seulement vers l'API Kubernetes.
- `EVENTS_TOKEN` : secret (jamais dans un manifeste en clair). Sans lui, `POST /api/events` n'existe pas.

## Code

- Go, bibliothèque standard + client-go. Identifiants en anglais, commentaires en français (le pourquoi).
- Paquets : `cmd/sentinel` (main), `internal/watch` (état), `internal/repair` (décisions, plafonds, exclusions),
  `internal/links` (liens issus des Ingress), `internal/api` (API JSON uniquement, sans pages HTML),
  `internal/config` (réglages).
- Tests Go : décisions de réparation (seuils, plafond, exclusions, dry-run) sur des objets construits en test ;
  client-go `fake` pour le redémarrage ; `httptest` pour l'API (formes JSON et droits d'accès).
- Réglages par variables d'environnement (posées par les manifestes) : `NOT_READY_AFTER`, `REPAIR_AFTER`,
  `REPAIR_MAX_PER_HOUR`, `DRY_RUN`, `LISTEN_ADDR`, `GROUPS_HEADER`, `METRICS_INTERVAL`, `METRICS_RETENTION`, `METRICS_DIR`, `SATURATION_PERCENT`, `SATURATION_SAMPLES`, `EVENTS_TOKEN`.

## Livraison

- Tag `vX.Y.Z` (livraisons repowarden) → CI du dépôt GitLab de déploiement : construit l'image avec `ko` (sans
  démon Docker), la pousse dans Nexus `docker-hosted`, met à jour la version dans les manifestes → Argo CD synchronise.
  Commande : `KO_DOCKER_REPO=<registre Nexus docker-hosted>/devzone-sentinel ko build --bare --tags <tag> ./cmd/sentinel`.
- Les manifestes (Deployment, Service, Ingress x2, RBAC, NetworkPolicy) vivent dans le dépôt de déploiement GitLab
  (phase 2).
