# devzone-sentinel

Sentinelle de la plateforme devzone : **surveille toutes les applications du cluster et répare prudemment celles qui
sont en erreur**. L'interface utilisateur est une application Next.js dans le dépôt séparé `devzone-sentinel-web`
(phase 2). Sentinel ne sert qu'une API JSON (contrat dans [docs/api.md](docs/api.md)).

| Route | Qui | Contenu |
|---|---|---|
| `GET /healthz` | public | `ok` |
| `GET /api/me` | toujours autorisé | groupes et droits de l'appelant |
| `GET /api/links` | rôle `portail` ou `superadmin` | liens vers les services de la plateforme |
| `GET /api/apps` | rôle `superadmin` | état en direct des applications, réparations et leur historique |
| `GET /api/history?limit=` | rôle `superadmin` | historique des réparations |
| `GET /api/metrics?metric=&scope=&name=&range=&step=` | rôle `superadmin` | séries CPU et mémoire (nœuds, namespaces, applications) |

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
