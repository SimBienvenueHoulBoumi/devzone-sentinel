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
