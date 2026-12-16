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
| 403 | `{"error":"forbidden"}` | droits insuffisants |
| 404 | `{"error":"not_found"}` | route inconnue |
