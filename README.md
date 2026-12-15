# devzone-sentinel

Sentinelle de la plateforme devzone : **surveille toutes les applications du cluster et répare prudemment celles qui
sont en erreur**, et sert de **portail** (liens vers les services) à la place de Homepage. Service Go qui tourne dans
le cluster, déployé par Argo CD.

| Page | Qui | Contenu |
|---|---|---|
| `/` | rôle `portail` | liens vers les services de la plateforme |
| `/supervision` | rôle `superadmin` (seul le superadmin de la plateforme) | état en direct des applications, réparations et leur historique |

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
