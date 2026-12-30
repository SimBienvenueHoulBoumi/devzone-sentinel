# devzone-sentinel

Sentinelle de la plateforme devzone : **surveille toutes les applications du cluster et répare prudemment celles qui
sont en erreur**. L'interface utilisateur est une application Next.js dans le dépôt séparé `devzone-sentinel-web`
(phase 2). Sentinel ne sert qu'une API JSON (contrat dans [docs/api.md](docs/api.md)).

| Route | Qui | Contenu |
|---|---|---|
| `GET /healthz` | public | `ok` |
| `GET /api/me` | toujours autorisé | groupes et droits de l'appelant |
| `GET /api/links` | rôle `portal` ou `superadmin` | liens vers les services de la plateforme |
| `GET /api/apps` | rôle `superadmin` | état en direct des applications, réparations et leur historique |
| `GET /api/repairs`, `POST /api/repairs/{id}/apply` | rôle `superadmin` | incidents en cours, leur cause et leur réparation ; accord donné à une action |
| `GET /api/history?limit=` | rôle `superadmin` | historique des réparations |
| `GET /api/metrics?metric=&scope=&name=&range=&step=` | rôle `superadmin` | séries CPU et mémoire (nœuds, namespaces, applications) |
| `GET /api/events?limit=` | rôle `superadmin` | événements récents (saturations, pannes, réparations, sondes) |
| `GET /api/events/stream` | rôle `superadmin` | flux SSE des événements, reprise par `Last-Event-ID` |
| `POST /api/events` | jeton `EVENTS_TOKEN` (sondes) | publication d'un événement par une sonde ; 404 si `EVENTS_TOKEN` est vide |

## Événements

Sentinel garde les 1 000 derniers événements : débuts et fins de saturation d'un nœud (CPU ou mémoire au-dessus de
`SATURATION_PERCENT` pendant `SATURATION_SAMPLES` mesures), applications en erreur ou rétablies, réparations et
leur résultat. Les sondes de l'hôte publient aussi leurs alertes avec `POST /api/events`, authentifié par
`EVENTS_TOKEN` (60 requêtes par minute au plus).

Les événements suivent la même persistance que les métriques (`METRICS_DIR`). Détails, format et exemples :
[docs/api.md](docs/api.md) et [docs/conception.md](docs/conception.md).

## Réglages

Variables d'environnement, toutes facultatives (valeur par défaut entre parenthèses) :

| Variable | Défaut | Rôle |
|---|---|---|
| `NOT_READY_AFTER` | `10m` | durée sans répliques prêtes avant qu'une application soit en erreur |
| `REPAIR_AFTER` | `10m` | durée en erreur avant une réparation |
| `REPAIR_MAX_PER_HOUR` | `3` | réparations maximum par application et par heure (`0` désactive) |
| `DRY_RUN` | `false` | décide et journalise sans rien modifier |
| `LISTEN_ADDR` | `:8080` | adresse d'écoute HTTP |
| `GROUPS_HEADER` | `X-Auth-Request-Groups` | en-tête des groupes transmis par le SSO |
| `METRICS_INTERVAL` | `30s` | cadence de collecte des métriques |
| `METRICS_RETENTION` | `24h` | fenêtre gardée en mémoire pour les métriques |
| `METRICS_DIR` | vide | répertoire des instantanés (métriques et événements) ; vide désactive la persistance |
| `SATURATION_PERCENT` | `90` | seuil de saturation d'un nœud, en pourcentage de l'allouable (0 à 100) |
| `SATURATION_SAMPLES` | `3` | mesures consécutives au-dessus du seuil avant l'événement de début |
| `EVENTS_TOKEN` | vide | jeton des sondes pour `POST /api/events` ; vide désactive la route. Le fournir par un secret |
| `AGENT_SIGNING_KEY_FILE` | vide | fichier contenant la graine Ed25519 (base64url) des instructions signées ; vide désactive les routes d'audit et l'exposition de la clé publique |
| `ACTIVITY_RETENTION_DAYS` | `7` | délai initial de conservation des activités résolues, en jours (`0` : ne jamais supprimer) ; remplacé par le réglage `activity.retentionDays` |
| `ACTIVITY_PRUNE_INTERVAL` | `1h` | fréquence du ménage de l'activité |

## Métriques

Sentinel collecte l'usage CPU et mémoire via l'API `metrics.k8s.io` (metrics-server), toutes les `METRICS_INTERVAL`
(30 s par défaut). Les valeurs gardent 24 h (`METRICS_RETENTION`) en mémoire, en tampon circulaire par série.

- Persistance : si `METRICS_DIR` est renseigné, un instantané JSON versionné est écrit dans ce répertoire toutes les
  5 min et à l'arrêt, de façon atomique. Au démarrage, il est rechargé en écartant les points hors fenêtre.
  Sans `METRICS_DIR`, les courbes repartent de zéro après un redémarrage.
- Sans metrics-server, un seul avertissement est journalisé et l'API renvoie des séries vides.
- Le format de l'API est indépendant du stockage : un backend Prometheus pourra être branché derrière la même route
  sans changer le contrat.
- RBAC requis : `get` et `list` sur `metrics.k8s.io` (ressources `nodes` et `pods`), en lecture seule. Ce dépôt ne
  contient pas de manifestes RBAC ; ce droit est à ajouter dans le dépôt de déploiement.

Conception complète : [docs/conception.md](docs/conception.md).

## Circuit

- Code : ce dépôt (GitHub, public), suivi des tickets et livraisons par repowarden. Le code est écrit par délégation
  à opencode (`repowarden agents delegate <n>`), relu avant chaque PR.
- Image : construite avec `ko` dans devzone (runner GitLab du cluster) à chaque nouveau tag, publiée dans Nexus
  (`docker-hosted`).
- Déploiement : Argo CD, depuis un dépôt GitLab privé réservé au superadmin (manifestes et version déployée).

## Développement

```bash
go vet ./... && go test ./...
```

### Lancer l'API en local

Hors d'un pod, sentinel utilise la configuration de `kubectl` (`KUBECONFIG`, sinon `~/.kube/config`, contexte
courant) : l'API tourne sur le poste, branchée sur le cluster de ce contexte.

```bash
LISTEN_ADDR=127.0.0.1:8090 go run ./cmd/sentinel
curl -H "X-Auth-Request-Groups: superadmin" http://127.0.0.1:8090/api/apps
```

- Hors cluster, les réparations sont simulées (`DRY_RUN=true`) tant que `DRY_RUN` n'est pas défini : un lancement
  local ne redémarre aucune application par surprise. `DRY_RUN=false` les rend réelles.
- Sans `CLUSTERS_CONFIGMAP`, le cluster du contexte `kubectl` compte comme connecté (`/api/setup`) : la console
  s'ouvre sans agent enregistré.
- Les droits viennent de l'en-tête `X-Auth-Request-Groups` (`portal`, `superadmin`), posé en production par le SSO.
- Pour l'interface : `devzone-sentinel-web`, `SENTINEL_API_URL=http://127.0.0.1:8090 DEV_GROUPS=superadmin npm run dev`.

## Licence

devzone est publié sous la [Business Source License 1.1](LICENSE). Vous pouvez l’utiliser librement, y compris en
production et en entreprise ; vous ne pouvez pas le vendre ni le proposer à des tiers comme service. Chaque version passe
sous licence Apache 2.0 quatre ans après sa publication.
