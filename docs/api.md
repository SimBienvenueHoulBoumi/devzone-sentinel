# Contrat API JSON de devzone-sentinel

Ce document décrit l'API JSON exposée par `devzone-sentinel`. C'est le contrat avec
l'application frontend `devzone-sentinel-web`.

Toutes les réponses (succès et erreurs) utilisent `Content-Type: application/json; charset=utf-8`.
Les dates sont encodées en RFC 3339 (UTC). Les noms de champs sont en camelCase.

L'authentification repose sur l'en-tête configuré par `GROUPS_HEADER` (défaut `X-Auth-Request-Groups`).
Un en-tête absent ou vide signifie qu'aucun groupe n'est porté, donc aucun droit.
Les groupes sont séparés par des virgules ; les espaces autour sont ignorés.

## Routes

### `GET /healthz`

Point de santé public. Aucune authentification requise.

Réponse (200) :

```text
ok
```

### `GET /api/me`

Retourne les groupes et droits de l'appelant. Répond toujours 200, même sans groupe.

Réponse :

```json
{
  "groups": ["portail", "superadmin"],
  "canPortal": true,
  "canSupervise": true
}
```

Sans groupe :

```json
{
  "groups": [],
  "canPortal": false,
  "canSupervise": false
}
```

### `GET /api/links`

Retourne la liste des liens de services découverts depuis les Ingress du cluster.
Exige le rôle `portail` ou `superadmin`, sinon 403.

Réponse :

```json
[
  {
    "name": "My App",
    "description": "Desc",
    "group": "Tools",
    "url": "https://app.example.com/x"
  }
]
```

Erreur 403 : `{"error":"forbidden"}`.

### `GET /api/apps`

Retourne l'état des applications supervisées.
Exige le rôle `superadmin`, sinon 403.

Réponse :

```json
[
  {
    "namespace": "ns",
    "name": "api",
    "kind": "Deployment",
    "healthy": false,
    "reason": "NotReady",
    "since": "2026-01-01T00:20:00Z",
    "repairsLastHour": 2
  }
]
```

Erreur 403 : `{"error":"forbidden"}`.

### `GET /api/history?limit=100`

Retourne l'historique des réparations, du plus récent au plus ancien.
Exige le rôle `superadmin`, sinon 403.

Paramètre de requête :
- `limit` : nombre maximum d'entrées retournées (défaut `100`, borné à `500`).
  Une valeur invalide ou négative est ignorée (défaut appliqué).

Réponse :

```json
[
  {
    "time": "2026-01-01T00:35:00Z",
    "namespace": "ns",
    "name": "api",
    "kind": "Deployment",
    "action": "Restart",
    "reason": "NotReady",
    "result": "ok",
    "dryRun": false
  }
]
```

Erreur 403 : `{"error":"forbidden"}`.

### `GET /api/metrics`

Retourne les séries d'usage CPU et mémoire collectées par sentinel (voir `docs/conception.md`, section « Métriques »).
Exige le rôle `superadmin`, sinon 403.

Paramètres de requête (tous validés, toute valeur invalide donne 400) :
- `metric` (requis) : `cpu` ou `memory`.
- `scope` (requis) : `node`, `namespace` ou `app`.
- `name` (facultatif) : ne garder que la série portant ce nom. Pour `app`, le nom est `<namespace>/<application>`.
- `range` (défaut `1h`, max `24h`) : fenêtre remontant depuis maintenant. Durée Go (`30m`, `6h`, `24h`) ; `d` n'est pas accepté.
- `step` (défaut `30s`, min `30s`) : pas de rééchantillonnage. Chaque tranche alignée sur l'epoch prend la moyenne de ses points.

Unité des valeurs :
- `scope=node` : `percent`, pourcentage de l'allouable du nœud (CPU ou mémoire) ;
- `scope=namespace` ou `scope=app` : `millicores` pour `cpu` (1000 = un cœur), `bytes` pour `memory`.

Chaque point est un couple `[unix_secondes, valeur]`, dans l'ordre chronologique. Une série sans point dans la
fenêtre est omise. Sans metrics-server, `series` est une liste vide (jamais d'erreur).

Requête : `GET /api/metrics?metric=cpu&scope=node&range=1h&step=30s`

Réponse :

```json
{
  "metric": "cpu",
  "unit": "percent",
  "series": [
    {
      "labels": {"scope": "node", "name": "node-1"},
      "points": [[1767229200, 41.5], [1767229230, 39.0]]
    }
  ]
}
```

Erreurs : 403 `{"error":"forbidden"}` ; 400 `{"error":"bad_request"}` pour un paramètre invalide.

### Toute autre route

Répond 404 JSON :

```json
{"error":"not_found"}
```

Cela inclut `GET /` et toute route non documentée ci-dessus. Il n'est servi
aucune page HTML ni aucun fichier statique par sentinel.

## Codes d'erreur

| Code HTTP | Corps JSON | Signification |
|-----------|------------|---------------|
| 400 | `{"error":"bad_request"}` | paramètre de requête invalide (`/api/metrics`) |
| 403 | `{"error":"forbidden"}` | droits insuffisants |
| 404 | `{"error":"not_found"}` | route inconnue |
