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

## Portail

- `/` : liens vers les services, découverts depuis les Ingress du cluster (annotations `devzone.sentinel/name`,
  `devzone.sentinel/description`, `devzone.sentinel/group` ; même principe que la découverte de Homepage).
- `/supervision` : tableau des applications (état, depuis quand, réparations), historique ; rafraîchi
  automatiquement.
- Accès : derrière Traefik et l'authentification de la plateforme (oauth2-proxy + Zitadel) ; `/` exige le rôle
  `portail`, `/supervision` le rôle `superadmin` (middlewares SSO distincts posés sur deux routes). Le service fait aussi
  confiance à l'en-tête de groupes transmis par le middleware, effacé à l'entrée (même règle que Nexus), pour
  n'afficher que ce qui est permis.
- Interface en HTML rendu côté serveur (`html/template`), sans dépendance front.

## Sécurité

- RBAC minimal : `get/list/watch` sur deployments, statefulsets, daemonsets, pods, ingresses, events ; `patch` sur
  deployments et statefulsets (redémarrage) ; `create` sur events. Rien d'autre.
- Image distroless, utilisateur non root, système de fichiers en lecture seule, aucun privilège.
- NetworkPolicy : entrée seulement depuis Traefik ; sortie seulement vers l'API Kubernetes.

## Code

- Go, bibliothèque standard + client-go. Identifiants en anglais, commentaires en français (le pourquoi).
- Paquets : `cmd/sentinel` (main), `internal/watch` (état), `internal/repair` (décisions, plafonds, exclusions),
  `internal/portal` (HTTP, pages), `internal/config` (réglages).
- Tests Go : décisions de réparation (seuils, plafond, exclusions, dry-run) sur des objets construits en test ;
  client-go `fake` pour le redémarrage ; `httptest` pour les pages et les droits d'accès.
- Réglages par variables d'environnement (posées par les manifestes) : `NOT_READY_AFTER`, `REPAIR_AFTER`,
  `REPAIR_MAX_PER_HOUR`, `DRY_RUN`, `LISTEN_ADDR`, `GROUPS_HEADER`.

## Livraison

- Tag `vX.Y.Z` (livraisons repowarden) → CI du dépôt GitLab de déploiement : construit l'image avec `ko` (sans
  démon Docker), la pousse dans Nexus `docker-hosted`, met à jour la version dans les manifestes → Argo CD synchronise.
  Commande : `KO_DOCKER_REPO=<registre Nexus docker-hosted>/devzone-sentinel ko build --bare --tags <tag> ./cmd/sentinel`.
- Les manifestes (Deployment, Service, Ingress x2, RBAC, NetworkPolicy) vivent dans le dépôt de déploiement GitLab
  (phase 2).
