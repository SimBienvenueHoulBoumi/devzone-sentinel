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

- Action : `rollout restart` (annotation `kubectl.kubernetes.io/restartedAt` sur le gabarit de pods), jamais de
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
- Mode `dryRun` (réglage) : décide et journalise sans rien modifier.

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

## Portail

L'interface utilisateur est une application Next.js dans le dépôt séparé `devzone-sentinel-web` (déploiement et
image propres, phase 2). Sentinel ne sert aucune page HTML : il expose uniquement une API JSON.

Routes de l'API (contrat dans `docs/api.md`) :

| Route | Droits | Contenu |
|---|---|---|
| `GET /healthz` | public | `ok` |
| `GET /api/me` | toujours autorisé | `{groups, canPortal, canSupervise}` |
| `GET /api/links` | `portail` ou `superadmin` | liste des liens de services (découverts depuis les Ingress, annotations `devzone.sentinel/name`, `devzone.sentinel/description`, `devzone.sentinel/group`) |
| `GET /api/apps` | `superadmin` | état des applications (état, depuis quand, réparations dans l'heure) |
| `GET /api/history?limit=` | `superadmin` | historique des réparations (du plus récent au plus ancien, défaut 100, max 500) |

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
  `REPAIR_MAX_PER_HOUR`, `DRY_RUN`, `LISTEN_ADDR`, `GROUPS_HEADER`, `METRICS_INTERVAL`, `METRICS_RETENTION`, `METRICS_DIR`.

## Sécurité

- RBAC minimal : `get/list/watch` sur deployments, statefulsets, daemonsets, pods, ingresses, events ; `patch` sur
  deployments et statefulsets (redémarrage) ; `create` sur events. Rien d'autre.
- Image distroless, utilisateur non root, système de fichiers en lecture seule, aucun privilège.
- NetworkPolicy : entrée seulement depuis Traefik ; sortie seulement vers l'API Kubernetes.

## Code

- Go, bibliothèque standard + client-go. Identifiants en anglais, commentaires en français (le pourquoi).
- Paquets : `cmd/sentinel` (main), `internal/watch` (état), `internal/repair` (décisions, plafonds, exclusions),
  `internal/links` (liens issus des Ingress), `internal/api` (API JSON uniquement, sans pages HTML),
  `internal/config` (réglages).
- Tests Go : décisions de réparation (seuils, plafond, exclusions, dry-run) sur des objets construits en test ;
  client-go `fake` pour le redémarrage ; `httptest` pour l'API (formes JSON et droits d'accès).
- Réglages par variables d'environnement (posées par les manifestes) : `NOT_READY_AFTER`, `REPAIR_AFTER`,
  `REPAIR_MAX_PER_HOUR`, `DRY_RUN`, `LISTEN_ADDR`, `GROUPS_HEADER`, `METRICS_INTERVAL`, `METRICS_RETENTION`, `METRICS_DIR`.

## Livraison

- Tag `vX.Y.Z` (livraisons repowarden) → CI du dépôt GitLab de déploiement : construit l'image avec `ko` (sans
  démon Docker), la pousse dans Nexus `docker-hosted`, met à jour la version dans les manifestes → Argo CD synchronise.
  Commande : `KO_DOCKER_REPO=<registre Nexus docker-hosted>/devzone-sentinel ko build --bare --tags <tag> ./cmd/sentinel`.
- Les manifestes (Deployment, Service, Ingress x2, RBAC, NetworkPolicy) vivent dans le dépôt de déploiement GitLab
  (phase 2).
