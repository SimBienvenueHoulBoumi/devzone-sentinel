# Contrat API JSON de devzone-sentinel

Ce document décrit l'API JSON exposée par `devzone-sentinel`. C'est le contrat avec
l'application frontend `devzone-sentinel-web`.

Toutes les réponses (succès et erreurs) utilisent `Content-Type: application/json; charset=utf-8`.
Les dates sont encodées en RFC 3339 (UTC). Les noms de champs sont en camelCase.

L'authentification repose sur l'en-tête configuré par `GROUPS_HEADER` (défaut `X-Auth-Request-Groups`).
Un en-tête absent ou vide signifie qu'aucun groupe n'est porté, donc aucun droit.
Les groupes sont séparés par des virgules ; les espaces autour sont ignorés.

## Cluster lu

`GET /api/apps`, `/api/history`, `/api/metrics`, `/api/events`, `/api/events/stream` et `/api/repairs` acceptent
`?cluster=<id>` (identifiant de `GET /api/clusters`). Sans lui, ou avec celui du cluster de la console, rien ne change.
Pour un autre cluster, l'état vient de son agent, une fois par minute : mêmes règles de panne et de saturation, courbes
sur 24 h, journal propre au cluster, le tout en mémoire (perdu au redémarrage de la console).

- 404 `not_found` : cluster inconnu.
- 409 `agent_too_old` : son agent ne sait pas rapporter cet état ; il faut le mettre à jour.
- 503 `unavailable` : aucun rapport depuis 5 minutes. Un ancien état n'est jamais servi comme actuel ; les événements
  déjà reçus restent lisibles.

La console ne lance aucune réparation sur un cluster distant : `/api/history` y est vide et `/api/repairs` répond le
mode `off`, sans incident. `memory_recommended` n'y a pas de série.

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
  "groups": ["portal", "superadmin"],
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

Retourne la liste des liens de services découverts depuis les Ingress et les IngressRoute Traefik du cluster.
Les liens viennent des Ingress et des IngressRoute (`traefik.io/v1alpha1`) annotées `gethomepage.dev/enabled: "true"`, avec `gethomepage.dev/name`, `gethomepage.dev/description`, `gethomepage.dev/group` et `gethomepage.dev/href` ; à défaut de `href` (ou si elle n'est pas une URL `https://` valide), l'URL est `https://<host>/`.
Pour une IngressRoute, `<host>` est le premier hôte de `Host(`...`)` dans `spec.routes[0].match` ; une règle sans `Host(` n'est retenue que si elle porte un `href` https valide.
Si le CRD `IngressRoute` n'existe pas dans le cluster, sa source est ignorée sans erreur.
Les liens sont triés par groupe puis par nom ; deux liens de même URL ne sont listés qu'une fois (le premier selon ce tri est gardé).
Exige le rôle `portal` ou `superadmin`, sinon 403.

Réponse :

```json
[
  {
    "name": "My App",
    "description": "Desc",
    "group": "Tools",
    "url": "https://app.example.com/x",
    "roles": ["nexus", "nexus-read"],
    "allowed": true
  }
]
```

- `roles` : rôles qui ouvrent le service (un seul suffit), lus dans l'annotation `devzone.dev/roles` (séparés par des
  virgules), sinon dans le middleware `sso-<rôle>` de l'Ingress ; absent, le service est ouvert à tout utilisateur connecté.
- `allowed` : l'appelant porte l'un de ces rôles. Aide à l'affichage : l'accès lui-même est contrôlé par Traefik et Zitadel.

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
    "repairsLastHour": 2,
    "part": "application"
  }
]
```

`part` : `application` (déployée par un utilisateur), `service` (installé depuis la console) ou `platform` (pièce de la
plateforme ou de Kubernetes), d'après le namespace et le catalogue de l'agent.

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
    "dryRun": false,
    "author": "automatic"
  }
]
```

Erreur 403 : `{"error":"forbidden"}`.

### `GET /api/metrics`

Retourne les séries d'usage CPU et mémoire collectées par sentinel (voir `docs/conception.md`, section « Métriques »).
Exige le rôle `superadmin`, sinon 403.

Paramètres de requête (tous validés, toute valeur invalide donne 400) :
- `metric` (requis) : `cpu`, `memory`, `memory_request` (mémoire déclarée : requests des pods actifs, par `namespace` ou `app` seulement ; un namespace qui ne déclare rien vaut 0) ou `memory_recommended` (mémoire cible recommandée par le VPA, par `namespace` ou `app` ; aucune série sans VPA).
- `scope` (requis) : `node`, `namespace` ou `app`.
- `name` (facultatif) : ne garder que la série portant ce nom. Pour `app`, le nom est `<namespace>/<application>`.
- `range` (défaut `1h`, max `24h`) : fenêtre remontant depuis maintenant. Durée Go (`30m`, `6h`, `24h`) ; `d` n'est pas accepté.
- `step` (défaut `30s`, min `30s`) : pas de rééchantillonnage. Chaque tranche alignée sur l'epoch prend la moyenne de ses points.

Unité des valeurs :
- `scope=node` : `percent`, pourcentage de l'allouable du nœud (CPU ou mémoire) ;
- `scope=namespace` ou `scope=app` : `millicores` pour `cpu` (1000 = un cœur), `bytes` pour `memory`, `memory_request` et `memory_recommended`.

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

### `GET /api/events?limit=100`

Retourne les événements récents (saturations de nœuds, applications en erreur ou rétablies, réparations),
du plus récent au plus ancien. Exige le rôle `superadmin`, sinon 403.

Paramètre de requête :
- `limit` : nombre maximum d'événements (défaut `100`, borné à `1000`). Une valeur invalide ou négative
  est ignorée (défaut appliqué).

Chaque événement a la forme suivante :
- `id` : identifiant croissant, utilisé par `Last-Event-ID` sur le flux ;
- `time` : date RFC 3339 UTC, à la seconde ;
- `source` : `sentinel` pour les événements internes, `probe:<nom>` pour ceux d'une sonde ;
- `kind` : `saturation_start`, `saturation_end`, `app_unhealthy`, `app_recovered`, `repair`, `info`, `deployment` ou `settings` (émis par la console, source `console`), `cluster` (registre des clusters : enregistrement en source `console`, connexion, enregistrement effectif et injoignabilité en source `agent`), `node_pressure_start` et `node_pressure_end` (condition de pression mémoire, disque ou PID d'un nœud), `oom_kill` (conteneur tué par manque de mémoire) et `eviction` (pod évincé), tirés de la santé rapportée par l'agent, source `agent` ; ces genres sont émis par la console seule et refusés par `POST /api/events` ;
- `severity` : `info`, `warning` ou `critical` ;
- `subject` : cible de l'événement (nœud, ou `namespace/application`) ;
- `message` : texte lisible.

**Ménage.** Les activités résolues depuis plus que le délai `activity.retentionDays` (7 jours par défaut, voir
`/api/settings`) ne sont plus servies : une alerte (`app_unhealthy`, `saturation_start`) part avec sa fin
(`app_recovered`, `saturation_end`) quand la fin a passé le délai ; un événement isolé part quand il a passé le
délai. Une alerte encore ouverte n'est jamais retirée. Une application supprimée pendant qu'elle est en erreur
reçoit un `app_recovered` au message « <Kind> supprimé ». Au démarrage de la
console, les alertes encore ouvertes sont closes par leur événement de fin ; un problème toujours présent est
signalé de nouveau.

Requête : `GET /api/events?limit=5`

Réponse :

```json
[
  {
    "id": "42",
    "time": "2026-01-01T01:12:00Z",
    "source": "sentinel",
    "kind": "app_unhealthy",
    "severity": "critical",
    "subject": "shop/api",
    "message": "Deployment en erreur : CrashLoopBackOff"
  },
  {
    "id": "41",
    "time": "2026-01-01T01:10:00Z",
    "source": "probe:nginx",
    "kind": "info",
    "severity": "warning",
    "subject": "web",
    "message": "nginx répond en 2 s"
  }
]
```

Sans événement, la réponse est `[]`. Erreur 403 : `{"error":"forbidden"}`.

### `GET /api/events/stream`

Flux des événements en **Server-Sent Events** (`Content-Type: text/event-stream`). Exige le rôle `superadmin`,
sinon 403 (réponse JSON classique, sans flux).

Format : chaque événement est une ligne `id:` suivie d'une ligne `data:` contenant le JSON de l'événement
(celui de `GET /api/events`), puis une ligne vide. Un battement de cœur, commentaire `: heartbeat`, est envoyé
toutes les 25 secondes quand le flux est silencieux.

- **Reprise** : le client renvoie le dernier `id` reçu dans l'en-tête `Last-Event-ID` (le navigateur le fait
  seul avec `EventSource`). Le serveur rejoue alors les événements postérieurs, s'ils sont encore en mémoire.
- **Abonné trop lent** : le serveur coupe le flux plutôt que de ralentir les producteurs. Le client se reconnecte
  avec son `Last-Event-ID` et ne perd rien tant que l'écart reste dans les 1 000 derniers événements.
- **Déconnexion** : le serveur libère l'abonnement dès que le client ferme la connexion.

Requête :

```bash
curl -N -H 'X-Auth-Request-Groups: superadmin' -H 'Last-Event-ID: 41' \
  https://sentinel.example/api/events/stream
```

Réponse (extrait) :

```text
id: 42
data: {"id":"42","time":"2026-01-01T01:12:00Z","source":"sentinel","kind":"app_unhealthy","severity":"critical","subject":"shop/api","message":"Deployment en erreur : CrashLoopBackOff"}

: heartbeat

```

### `POST /api/events`

Permet à une sonde (par exemple `devzone-probes`) de publier un événement sur le tableau de bord.
**N'utilise pas l'en-tête des groupes** : l'accès repose sur un jeton partagé, `EVENTS_TOKEN`, présenté
en `Authorization: Bearer <jeton>`. Le jeton est comparé en temps constant ; il doit venir d'un secret,
jamais d'un fichier versionné.

Garde-fous :
- `EVENTS_TOKEN` vide : la route répond **404** (`{"error":"not_found"}`), comme si elle n'existait pas.
- jeton absent ou faux : **401** (`{"error":"unauthorized"}`), avec `WWW-Authenticate: Bearer`.
- débit : **60 requêtes par minute** au total, toutes sondes confondues ; au-delà, **429**
  (`{"error":"rate_limited"}`). Les requêtes non authentifiées ne consomment pas ce quota.
- corps : **4 Kio** au plus ; au-delà, **413** (`{"error":"payload_too_large"}`).

Corps (JSON) :
- `probe` (requis) : nom de la sonde, `[a-z0-9][a-z0-9_-]{0,62}`. Il forme la source `probe:<nom>` ;
- `kind` (requis) : l'une des valeurs listées plus haut ;
- `severity` (requis) : `info`, `warning` ou `critical` ;
- `subject` (facultatif) : au plus 200 caractères ;
- `message` (requis) : au plus 1 024 caractères.

**Confirmer les alertes ouvertes.** Avec un champ `open`, la requête ne publie pas un événement : elle donne la liste
complète des alertes que la sonde voit encore, `{"probe": "access", "open": [{"kind", "severity", "subject", "message"}]}`
(`kind` : `app_unhealthy` ou `saturation_start` ; `subject` requis ; 100 alertes et 128 Kio au plus). La console clôt les
autres alertes ouvertes par cette sonde et rouvre celles qui lui manquent. Une liste vide clôt toutes celles de la sonde ;
les alertes des autres sources ne sont jamais touchées. Réponse **200** : `{"closed": 1, "opened": 0}`.

La source ne se choisit pas : un champ `source` envoyé par la sonde est ignoré. Les champs inconnus sont ignorés.

Requête :

```bash
curl -X POST https://sentinel.example/api/events \
  -H "Authorization: Bearer $EVENTS_TOKEN" \
  -H 'Content-Type: application/json' \
  -d '{"probe":"nginx","kind":"info","severity":"warning","subject":"web","message":"nginx répond en 2 s"}'
```

Réponse **201** : l'événement enregistré, avec son `id` et sa `source` (`probe:nginx`).

```json
{
  "id": "43",
  "time": "2026-01-01T01:15:00Z",
  "source": "probe:nginx",
  "kind": "info",
  "severity": "warning",
  "subject": "web",
  "message": "nginx répond en 2 s"
}
```

Erreurs : 400 `{"error":"bad_request"}` (JSON invalide, champ hors règle) ; 401 ; 404 ; 405 (méthode
autre que GET ou POST) ; 413 ; 429.

### `GET /api/clusters`

Retourne la liste des clusters, dans cet ordre :

1. le cluster courant, nommé par `CLUSTER_NAME`, en premier et **réservé au superadmin** : un portail ne le voit pas ;
2. les clusters enregistrés par l'agent (voir `POST /api/clusters/registrations`), ouverts au rôle `portal` ou `superadmin`.

Un appelant sans l'un de ces rôles reçoit 403. Le cluster courant garde la forme qu'il avait avant le registre.

Réponse :

```json
[
  {
    "name": "devzone",
    "version": "v1.30.4",
    "connected": true,
    "nodes": [
      {"name": "node-1", "ready": true, "cpu": "3", "memory": "7907Mi"}
    ]
  },
  {
    "id": "7b2d9ff88844b6bd9e05d02a",
    "name": "lab-1",
    "environment": "dev",
    "status": "connected",
    "current": true,
    "lastSeen": "2026-12-17T10:00:30Z",
    "kubeVersion": "v1.31.0",
    "agentVersion": "v0.30.0",
    "nodes": [
      {"name": "node-1", "ready": true}
    ],
    "profile": {
      "distribution": "minikube",
      "architectures": ["arm64"],
      "allocatable": {"cpuMillicores": 4000, "memoryBytes": 8589934592},
      "storageClasses": [{"name": "standard", "provisioner": "k8s.io/minikube-hostpath", "default": true}],
      "ingressClasses": [],
      "tools": {"argocd": false, "certManager": false, "traefik": false}
    },
    "base": {
      "allowed": true,
      "phase": "done",
      "modules": [{"name": "gitlab", "sync": "Synced", "health": "Healthy", "url": "https://gitlab.example.org/", "canSleep": true}]
    }
  }
]
```

- Entrée d'un cluster enregistré : `status` vaut `pending` (aucun message de vie reçu), `connected` (un message de vie a moins de 45 s) ou `unreachable` (sinon) ; `lastSeen` est `null` tant qu'aucun message de vie n'a été reçu.
- `current` : vrai pour le cluster qui héberge la console (`LOCAL_CLUSTER_NAME`) ; absent des autres, et de tous si ce nom n'est pas réglé. Les liens, les applications, les mesures et les événements de l'API ne viennent que de lui.
- `profile` : profil détecté par l'agent dès sa connexion (distribution, architectures, ressources allouables cumulées, classes de stockage et d'ingress, outils du socle déjà présents) ; `null` tant qu'il n'a pas été reçu. Un message de vie sans profil garde le dernier connu.
- `base` : état du socle rapporté à chaque message de vie ; `null` pour un agent qui ne le rapporte pas. `allowed` dit si le propriétaire du cluster a autorisé le bootstrap (`devzonectl agent install --allow-bootstrap`) ; `phase` vaut `installing`, `applying`, `done` ou `failed` (avec `error`), absente avant toute installation ; `modules` donne la synchronisation et la santé de l'Application Argo CD de chaque module, et `url`, son adresse publique en https (tirée de son Ingress par Argo CD), absente pour un module sans Ingress ; une adresse qui n'est pas en https, contient des identifiants ou dépasse 2048 caractères fait refuser le message de vie. `canSleep` dit que le module peut être mis en veille, `asleep` qu'il l'est, `wakesOnVisit` qu'une visite le réveille (veille automatique ; absent, un administrateur le réveille), `removing` qu'il est en cours de retrait, `erasable` que ses données peuvent être effacées, `attention` que l'agent ne peut pas le remettre en état seul (une alerte est ouverte, `message` dit pourquoi) ; absents sinon.
- `cpu` et `memory` : capacité allouable du nœud, au format Kubernetes (cluster courant seulement).
- Aucun jeton ni empreinte n'est jamais renvoyé.

Erreurs : 403 `{"error":"forbidden"}` ; 503 `{"error":"unavailable"}` si l'API Kubernetes (cluster courant) ou la ConfigMap du registre ne répond pas.

### `POST /api/clusters/registrations`

Crée un enregistrement de cluster et renvoie son **jeton d'enregistrement**. Réservé au superadmin.

Requête :

```json
{
  "name": "lab-1",
  "environment": "dev",
  "configRepo": { "url": "git@github.com:team/config.git", "branch": "main", "path": "envs/dev" }
}
```

- `name` : minuscules, chiffres, `-` ou `_`, 63 caractères au plus ; `environment` : `dev`, `recette` ou `prod`.
- `configRepo` (facultatif) : dépôt de configuration que suit Argo CD sur le cluster. `url` en `https://`, `ssh://` ou `utilisateur@hôte:chemin`, sans espace ni métacaractère shell ; `branch` et `path` facultatifs (défauts de devzonectl : `main` et `.`), `path` relatif et sans `..`. `appNamespaces` (facultatif) : namespaces dont Argo CD suit aussi les Applications (`--config-app-namespaces`), noms DNS, sans `argocd`, au plus 10. Dépôt privé : `access` vaut `token` ou `ssh` et `credentialFile` donne le chemin du fichier sur le poste de l'utilisateur (`~` accepté), repris dans `--config-repo-token-file` ou `--config-repo-ssh-key`. Aucun identifiant ne passe par la console, seulement ce chemin. `credsPrefix` (facultatif, avec `access`) : préfixe d'URL terminé par `/` (propriétaire ou groupe) que l'URL du dépôt prolonge ; les mêmes identifiants servent alors aux autres dépôts privés de ce préfixe (`--config-repo-creds-prefix`).

Réponse 201 :

```json
{
  "registrationId": "f9a3768d0367175f9d5ff11c",
  "token": "q3V0...base64url...",
  "expiresAt": "2026-12-17T11:00:00Z",
  "command": "devzonectl agent install --platform https://devzone.internal --token q3V0... --allow-bootstrap --config-repo git@github.com:team/config.git --config-branch main --config-path envs/dev"
}
```

- `token` fait 32 octets aléatoires encodés en base64url. Il n'est **montré qu'une seule fois** : sentinel ne stocke que son empreinte SHA-256, dans la ConfigMap du registre (`CLUSTERS_CONFIGMAP`, défaut `sentinel-clusters`).
- Il est valable **1 heure** et n'est utilisable **qu'une seule fois**, par `POST /api/agents/register`.
- `command` est la commande d'installation prête à copier. Elle utilise `PLATFORM_URL` et porte toujours `--allow-bootstrap` : Argo CD, qui installe ensuite chaque service, est posé dès la connexion du cluster.

Erreurs : 400 `{"error":"bad_request"}` (nom, environnement ou dépôt hors règle) ; 403 ; 405 ; 409 `{"error":"conflict"}` si la ConfigMap a changé pendant l'écriture ; 503 `{"error":"unavailable"}` si `PLATFORM_URL` n'est pas configuré ou si la ConfigMap du registre est absente.

### `POST /api/agents/register`

Échange un jeton d'enregistrement contre l'identité du cluster. **Sans SSO** : le jeton fait foi. Limité à 30 requêtes par minute et par adresse (`/api/agents/*`).

Requête (envoyée par l'agent au démarrage) :

```json
{
  "token": "q3V0...",
  "kubeVersion": "v1.31.0",
  "agentVersion": "0.1.0",
  "nodes": [{"name": "node-1", "ready": true}]
}
```

Réponse 201 :

```json
{"clusterId": "7b2d9ff88844b6bd9e05d02a", "agentToken": "..."}
```

- `agentToken` est le jeton d'identité propre au cluster : 32 octets, stocké haché, renouvelable. Il n'est renvoyé qu'ici ; l'agent le range dans son propre Secret.
- Si `AGENT_SIGNING_KEY_FILE` est configuré, la réponse porte aussi `signingPublicKey` : la clé publique Ed25519 (32 octets, base64url brut) qui vérifie les instructions de la plateforme. Absente sans clé configurée.
- Le jeton d'enregistrement est consommé dès l'échange réussi.

Erreurs : 401 `{"error":"unauthorized"}`, **sans détail**, pour un jeton inconnu, expiré ou déjà utilisé ; 400 si les données rapportées sont hors bornes (plus de 500 nœuds, champs de plus de 253 caractères) ; 405 ; 409 si la ConfigMap a changé pendant l'écriture (le jeton n'est pas consommé, l'agent peut réessayer) ; 429 `{"error":"rate_limited"}` ; 503.

### `GET /api/agents/connect`

Liaison WebSocket de l'agent, maintenue en permanence. **Sans SSO**, authentifiée par `Authorization: Bearer <agentToken>`. Limitée comme `POST /api/agents/register`.

- Jeton absent ou inconnu : 401 `{"error":"unauthorized"}` avant la mise à niveau.
- Chaque message de vie est un texte JSON, envoyé toutes les 15 s environ :

```json
{"type": "heartbeat", "kubeVersion": "v1.31.0", "agentVersion": "0.1.0", "nodes": [{"name": "node-1", "ready": true}], "profile": {…}, "base": {…}, "health": {"pressure": [{"node": "node-1", "condition": "MemoryPressure"}], "oomKills": [{"namespace": "gitlab", "pod": "web-1", "container": "webservice", "at": "2026-12-27T17:50:00Z"}], "evictions": []}}
```

- `profile` et `base` sont facultatifs et bornés (voir `GET /api/clusters`) ; hors bornes, le message ferme la liaison.
- `health` (facultatif) : nœuds dont `MemoryPressure`, `DiskPressure` ou `PIDPressure` vaut `True`, conteneurs tués par manque de mémoire et pods évincés récents (32 entrées au plus par liste, message d'éviction de 200 caractères au plus ; au-delà, ou pour une autre condition, le message de vie est refusé). La console publie chaque fait une seule fois : le début et la fin d'une pression, chaque nouvel arrêt (`oom_kill`, gravité `critical`), chaque nouvelle éviction (`eviction`, `warning`). Au premier message de vie après son démarrage, elle ne republie pas un arrêt ou une éviction plus ancien que ce démarrage.
- Un message dont le `type` n'est ni `heartbeat`, ni `inventory`, ni `bootstrap`, ni `remove-module`, ni `upgrade`, ou mal formé, ferme la liaison (code WebSocket 1008).
- Le serveur peut envoyer une **instruction signée** sur la même liaison, par exemple après `POST /api/clusters/{id}/audit` :

```json
{
  "type": "instruction",
  "id": "0123456789abcdef0123456789abcdef",
  "action": "inventory",
  "nonce": "base64url...",
  "issuedAt": "2026-12-20T12:00:00Z",
  "expiresAt": "2026-12-20T12:01:00Z",
  "signature": "base64url..."
}
```

- Une instruction peut porter `params` (action `bootstrap` : `"modules=traefik,cert-manager"` ; action `remove-module` : `"module=harbor"` ; action `upgrade` : `"version=v0.30.0"`), une seule ligne de 1024 octets au plus.
- La signature est Ed25519 (64 octets, base64url brut) sur la chaîne exacte `id\naction\nnonce\nissuedAt\nexpiresAt`, suivie de `\nparams` si `params` n'est pas vide (un saut de ligne entre chaque champ, dates RFC 3339 UTC telles qu'envoyées). L'agent vérifie la clé publique reçue à l'enregistrement, la liste fermée d'actions, une validité de 60 s au plus et l'unicité du nonce.
- Pour l'action `inventory`, l'agent répond `{ "type": "inventory", "nonce": "<celui de l'instruction>", "inventory": { … } }`. Le nonce est à usage unique ; toute réponse inconnue, rejouée, expirée ou hors bornes ferme la liaison. La plateforme valide l'inventaire brut puis calcule elle-même les contrôles.
- Pour l'action `bootstrap`, l'agent répond aussitôt `{ "type": "bootstrap", "nonce": "…", "accepted": true }`, ou `accepted: false` avec `error` parmi `not_allowed`, `invalid_modules`, `busy`. L'avancement suit ensuite dans `base`. L'action `remove-module` reçoit la même réponse, de type `remove-module`. L'action `upgrade` répond de même, de type `upgrade`, avec `error` parmi `not_allowed`, `invalid_version`, `failed` ; l'agent redémarre ensuite sur sa nouvelle version.
- Sans message pendant 45 s, la liaison est fermée et le cluster devient `unreachable`.
- Un événement `cluster` est publié à la première connexion, puis à chaque passage à l'état injoignable.
- Chaque instruction envoyée publie un événement `cluster` de source `console` dans Activité : le cluster en sujet, l'action et l'auteur dans le message, l'heure de l'événement.

### `GET /api/setup`

Indique si l'installation a au moins un cluster connecté, et si son socle est installé. Portail ou superadmin ; 403 sinon.

```json
{"clusterConnected": true, "baseReady": false}
```

`baseReady` est vrai quand un cluster connecté rapporte son socle installé (phase `done`, ou modules rapportés sans phase après un redémarrage de l'agent) et chaque module sain (`Healthy`, synchronisé `Synced` ou `External`), et toujours vrai en lancement local. Une plateforme installée le reste : les deux champs sont alors vrais pour de bon, même si un service redémarre ou si l'agent se tait, et la panne se voit dans la console. La console reste sur l'onboarding tant qu'il est faux : tout est configuré avant l'accès au tableau de bord.

Vrai dès qu'au moins un cluster est « connecté » au sens de `GET /api/clusters`. Les états (connexions, derniers messages de vie) sont en mémoire : ils repartent de zéro au redémarrage de sentinel, les agents se reconnectent.

### `POST /api/clusters/{id}/audit`

Demande à l'agent connecté d'un cluster enregistré un inventaire frais. Réservé au **superadmin**. Requiert `AGENT_SIGNING_KEY_FILE` et une liaison WebSocket active.

Réponse **202** :

```json
{"instructionId": "0123456789abcdef0123456789abcdef", "expiresAt": "2026-12-20T12:01:00Z"}
```

- L'instruction signée part sur la liaison `/api/agents/connect` du cluster ; sa durée de validité est de 60 s.
- Un événement `cluster` (source `console`, gravité `info`) est publié dans Activité avec le cluster, `inventory` et l'auteur (`X-Auth-Request-User`, ou `console`).
- Erreurs : 403 ; 404 `{"error":"not_found"}` si le cluster est inconnu ; 405 ; 503 `{"error":"unavailable"}` sans clé configurée, sans agent connecté ou si le registre est indisponible.

### `GET /api/clusters/{id}/audit`

Renvoie le dernier rapport d'audit calculé par la plateforme pour le cluster. Ouvert au rôle `portal` ou `superadmin`.

```json
{
  "clusterId": "7b2d9ff88844b6bd9e05d02a",
  "generatedAt": "2026-12-20T12:00:02Z",
  "checks": [
    {"id": "image-without-tag", "ok": true, "findings": []},
    {"id": "container-root", "ok": false, "findings": [
      {"namespace": "devzone-apps", "kind": "Pod", "name": "shop-api-1", "container": "api", "message": "container may run as root"}
    ]},
    {"id": "missing-resource-limits", "ok": true, "findings": []},
    {"id": "ingress-without-tls", "ok": true, "findings": []}
  ]
}
```

- Les quatre contrôles sont toujours présents dans cet ordre : image sans tag (un digest `@sha256:…` est accepté), conteneur pouvant s'exécuter en root (contexte du conteneur, sinon du Pod ; sans indication Kubernetes exécute root), limites CPU ou mémoire absentes, Ingress sans entrée TLS. Chaque constat porte `namespace`, `kind`, `name`, `container` le cas échéant, et un `message` produit par la plateforme.
- Les données d'inventaire envoyées par l'agent sont validées et bornées (1 Mio, nombre d'éléments et longueur des champs) puis ne dictent jamais le verdict : les contrôles sont calculés côté plateforme.
- Erreurs : 403 ; 404 `{"error":"not_found"}` si le cluster est inconnu ou n'a pas encore de rapport ; 405 ; 503 sans clé configurée ou si le registre est indisponible. Les rapports sont en mémoire et repartent à vide au redémarrage de sentinel.

### `GET /api/deployments`

Liste les applications déployées par la console : les `Application` Argo CD générées par l'`ApplicationSet`
`applications`. Les applications créées à la main ne sont pas listées.
Exige le rôle `superadmin`, sinon 403.

Réponse :

```json
[
  {
    "namespace": "devzone-apps",
    "name": "devzone-apps-shop-api",
    "image": "harbor.devzone.internal/shop/api:1.2.3",
    "host": "shop-api.devzone.internal",
    "sync": "Synced",
    "health": "Healthy",
    "message": "successfully synced",
    "lastDeployed": "2026-01-01T10:00:00Z"
  }
]
```

- `sync` : `Synced`, `OutOfSync`… (état de synchronisation Argo CD) ;
- `health` : `Healthy`, `Progressing`, `Degraded`… (santé Argo CD) ;
- `message` : dernier message de condition, ou de la dernière opération ;
- `lastDeployed` : date RFC 3339 de la fin de la dernière opération ; vide si elle n'existe pas encore.

Un champ absent dans Argo CD reste vide (chaîne vide), sans erreur. Sans application, la réponse est `[]`.

Erreurs : 403 `{"error":"forbidden"}` ; 503 `{"error":"unavailable"}` si Argo CD ne répond pas.

### `POST /api/deployments`

Déploie une application : la demande est validée, puis son `values.yaml` est écrit dans le projet GitLab
(`DEPLOY_PROJECT`), dans `apps/<namespace>/<name>/values.yaml`, par un commit sur `main`.
Sentinel n'écrit jamais dans Kubernetes : c'est Argo CD qui applique le changement.
Exige le rôle `superadmin`, sinon 403.

Corps (JSON) :

```json
{
  "namespace": "devzone-apps",
  "name": "shop-api",
  "image": "harbor.devzone.internal/shop/api:1.2.3",
  "port": 8080,
  "replicas": 2,
  "role": "portal",
  "resources": {"cpu": "500m", "memory": "512Mi"}
}
```

Règles de validation :
- `name` : nom DNS-1123 de 40 caractères au plus ;
- `namespace` : l'un des namespaces de `DEPLOY_NAMESPACES` (défaut `devzone-apps`) ;
- `image` : doit commencer par `DEPLOY_REGISTRY` (facultatif ; sans registre réglé, tout déploiement est refusé), avec un tag explicite ; le tag `latest` est refusé ;
- `port` : de 1 à 65535 ;
- `role` : l'un des rôles de `DEPLOY_ROLES` (défaut `portal`) ;
- `replicas` : de 1 à 5 ;
- `resources.cpu` : quantité Kubernetes positive, au plus `2` ;
- `resources.memory` : quantité Kubernetes positive, au plus `2Gi`.

Le `values.yaml` écrit contient `image`, `port`, `replicas`, `role`, `resources` et `host`
(`<name>.<DEPLOY_DOMAIN>`, défaut `devzone.internal`).

Le commit a pour message `deploy(<namespace>/<name>): <image>` et pour auteur l'en-tête `X-Auth-Request-User`
(défaut `console`). Un contenu identique à l'existant ne crée aucun commit.

Réponses :
- **201** : création. Corps : `{"namespace":"devzone-apps","name":"shop-api","image":"…","host":"shop-api.devzone.internal"}` ;
- **200** : mise à jour (même chemin Git). Même corps ;
- **422** : validation en échec, avec le détail de chaque champ fautif :

```json
{
  "error": "validation",
  "fields": [
    {"field": "image", "message": "le tag latest est refusé, utiliser un tag explicite"},
    {"field": "replicas", "message": "nombre de réplicas attendu entre 1 et 5"}
  ]
}
```

Autres erreurs : 400 `{"error":"bad_request"}` (JSON invalide) ; 403 ; 413 `{"error":"payload_too_large"}` (corps au-delà de 8 Kio) ;
429 `{"error":"rate_limited"}` ; 502 `{"error":"upstream_error"}` si GitLab échoue (le détail reste dans les journaux) ;
503 `{"error":"unavailable"}` si le jeton GitLab est absent ou illisible, ou si l'écriture n'est pas configurée.

Un événement `deployment` (source `console`) est publié sur le flux d'événements après succès.

Requête :

```bash
curl -X POST https://sentinel.example/api/deployments \
  -H 'X-Auth-Request-Groups: superadmin' \
  -H 'X-Auth-Request-User: alice' \
  -H 'Content-Type: application/json' \
  -d '{"namespace":"devzone-apps","name":"shop-api","image":"harbor.devzone.internal/shop/api:1.2.3","port":8080,"replicas":2,"role":"portal","resources":{"cpu":"500m","memory":"512Mi"}}'
```

### `DELETE /api/deployments/{namespace}/{name}`

Supprime un déploiement : le `values.yaml` est retiré de Git par un commit `undeploy(<namespace>/<name>)`, puis
Argo CD supprime l'application. La suppression est asynchrone.
Exige le rôle `superadmin`, sinon 403.

Réponse **202** : `{"status":"accepted"}`.

Erreurs : 404 `{"error":"not_found"}` si le déploiement n'existe pas dans Git ; 422 (namespace hors
`DEPLOY_NAMESPACES` ou nom invalide, même détail que `POST`) ; 429 ; 502 ; 503.

Requête :

```bash
curl -X DELETE -H 'X-Auth-Request-Groups: superadmin' -H 'X-Auth-Request-User: alice' \
  https://sentinel.example/api/deployments/devzone-apps/shop-api
```

Limite : `POST` et `DELETE` partagent **10 écritures par minute**, au-delà 429.

### Mises à jour : `/api/updates`

Réservé à `superadmin` (sinon 403). Hors cluster, ou sans client Kubernetes : 503. Jamais d'office :
l'administrateur lance la mise à jour. Les versions disponibles (`agent`, `sentinel`, `web`, au format `vX.Y.Z`)
viennent de deux endroits :

- **la publication** : la console lit au démarrage puis chaque jour le fichier `devzone-release.json` de la dernière
  version de devzone-agent, un jeu de versions essayées ensemble. La requête ne dit rien de l'utilisateur ni de la
  plateforme. `UPDATE_CHECK_URL` change l'adresse (HTTPS), `off` désactive cette lecture ;
- **l'installeur** : la ConfigMap `devzone-release`, écrite par infra-ansible ou `devzonectl up`.

Un seul jeu sert, entier : celui de la publication, sauf si l'une de ses versions est plus ancienne que celle de
l'installeur. Une console installée depuis le registre d'une organisation (paquet hors ligne) ne suit que son
installeur : les images publiées n'y sont pas forcément.

`GET` renvoie les versions en service (images des déploiements `sentinel` et `sentinel-web`, version rapportée par
chaque agent) et disponibles ; `update` n'est vrai que vers une version **plus récente** (un agent doit en plus être
connecté) :

```json
{
  "console": { "current": "v0.25.0", "available": "v0.26.0", "update": true },
  "web": { "current": "v0.30.0", "available": "v0.30.0", "update": false },
  "agents": [
    { "clusterId": "7b2d…", "cluster": "lab-1", "connected": true, "current": "v0.29.0", "available": "v0.30.0", "update": true }
  ],
  "available": true
}
```

`POST` lance la mise à jour et répond 202 `{ "agents": 1, "web": false, "console": true }` : instruction signée
`upgrade` vers chaque agent en retard, puis image de l'interface, puis image de la console (même dépôt, nouveau tag),
qui redémarre en dernier. Rien de plus récent : 409 `no_update`. Échec d'une mise à jour d'image : 502
`update_failed`. Le lancement et chaque réponse d'agent sont publiés dans l'activité.

### Réparations : `/api/repairs`

Réservé à `superadmin` (sinon 403).

`GET` renvoie le mode, la panne générale éventuelle et les incidents en cours, le plus ancien d'abord :

```json
{
  "mode": "active",
  "agentConnected": true,
  "generalFailure": null,
  "problems": [
    {
      "id": "3f0c…", "kind": "StatefulSet", "namespace": "gitlab", "name": "devzone-gitlab",
      "cause": "crash", "reason": "CrashLoopBackOff", "startedAt": "2026-12-28T20:00:00Z", "recovering": false,
      "action": "Restart", "decision": "automatic",
      "attempt": { "action": "Restart", "author": "automatic", "at": "2026-12-28T20:10:00Z", "state": "running" }
    }
  ]
}
```

- `cause` : `crash`, `not_ready`, `image_missing`, `out_of_memory`, `out_of_sync` (module), `disk_full` (nœud) ;
- `action` : `Restart`, `Resync`, `Rollback` (console seulement), `SetMemory` (GitLab et console) ; absente quand seule
  l'alerte est possible ;
- `decision` : `automatic`, `approval` (accord d'un superadmin) ou `alert_only` ;
- `held` : l'action automatique attend (`general_failure`, `identity_down`) ;
- `unavailable` : l'action ne peut pas partir (`agent_disconnected`, `agent_not_allowed`, `agent_too_old`) ;
- `attempt.state` : `running`, `repaired`, `not_repaired`, `refused`, avec `reason` ;
- `generalFailure` : `{ "reason": "node_not_ready" | "many_failures", "detail", "since" }`.

`POST /api/repairs/{id}/apply` lance l'action de l'incident, une seule fois, et répond 202. Refus en 409 : `expired`
(incident terminé), `already_applied`, `repairs_off`, `alert_only`, `busy`, ou une valeur de `unavailable`
(`not_installed_by_devzone` compris), ou un refus de l'agent : `no_previous_version`, `no_memory_limit`,
`limit_reached` (limite de mémoire déjà au plafond). Échec de l'action : 502 `repair_failed`. Chaque étape est publiée dans le flux
des événements (`repair`).

### Réglages : `/api/settings`

Réglages modifiables depuis la console : dépôt GitOps, registre, mode de réparation et jeton GitLab.
Toutes les routes exigent le rôle `superadmin`, sinon 403.

Les réglages non secrets sont stockés dans la ConfigMap `SETTINGS_CONFIGMAP` (défaut `sentinel-settings`), le jeton
dans le Secret `SETTINGS_SECRET` (défaut `sentinel-secrets`, clé `gitlab-token`). Les deux objets sont nommés :
sentinel ne lit et n'écrit que ceux-là, dans son namespace (`POD_NAMESPACE`). Les variables `DEPLOY_*` et `DRY_RUN`
ne servent que de valeurs initiales, tant qu'une clé n'est pas présente dans la ConfigMap.

Variable `SETTINGS_ALLOWED_HOSTS` : liste d'hôtes (séparés par des virgules) admis pour `gitops.url` et `registry.url`.
Vide, seuls les hôtes des valeurs initiales le sont. Elle est fournie par Ansible.

Aucun client HTTP sortant de sentinel (GitLab, Harbor) ne suit de redirection : une réponse 3xx est traitée comme un échec.

Les écritures utilisent le `resourceVersion` lu : une modification concurrente donne 409, jamais un écrasement silencieux.
Les modifications sont prises en compte à chaud, sans redémarrage : le mode de réparation bascule immédiatement,
et l'API de déploiement utilise le dépôt, le registre et le jeton à jour.

Clés de la ConfigMap (contrat avec l'infrastructure) :

| Clé | Valeur |
|-----|--------|
| `gitops.url` | URL `https://` de GitLab, sans chemin (ex. `https://gitlab.devzone.internal`) |
| `gitops.project` | projet des déploiements, au format `groupe/projet` |
| `gitops.branch` | branche Git (`main`) |
| `registry.url` | URL `https://` de Harbor, sans chemin ; vide sans registre |
| `registry.project` | projet Harbor des applications |
| `repair.mode` | `off` (aucune action, même demandée à la main), `dry-run` (rien d'automatique) ou `active` |
| `activity.retentionDays` | délai de conservation des activités résolues, en jours : `0` (ne jamais supprimer) à `3650` |

Le préfixe d'image accepté par `POST /api/deployments` devient `<hôte de registry.url>/<registry.project>/`.

#### `GET /api/settings`

Réponse (200) :

```json
{
  "gitops": {"url": "https://gitlab.devzone.internal", "branch": "main", "project": "plateforme/deploiements"},
  "registry": {"url": "https://harbor.devzone.internal", "project": "apps"},
  "repair": {"mode": "dry-run"},
  "activity": {"retentionDays": 7},
  "secrets": {"gitlabToken": {"present": true, "expiresAt": "2027-03-01T00:00:00Z"}}
}
```

La valeur du jeton n'est **jamais** renvoyée : seulement sa présence et sa date d'expiration (`null` si inconnue).

#### `PUT /api/settings`

Mise à jour partielle : seuls les champs fournis sont modifiés. Corps :

```json
{"gitops": {"branch": "release"}, "repair": {"mode": "active"}}
```

- **200** : même forme que `GET /api/settings`, avec les valeurs après écriture ;
- **422** : validation en échec, avec le détail de chaque champ (aucune écriture) :

```json
{
  "error": "validation",
  "fields": [
    {"field": "repair.mode", "message": "mode expected: off, dry-run or active"}
  ]
}
```

- **409** `{"error":"conflict"}` : la ConfigMap a changé entre la lecture et l'écriture ; relire puis réessayer ;
- **400** `{"error":"bad_request"}` : JSON invalide ou champ inconnu ;
- **503** `{"error":"unavailable"}` : la ConfigMap est absente (elle est créée par l'infrastructure, jamais par sentinel).

Chaque modification publie un événement `settings` (source `console`) qui nomme les champs modifiés et l'auteur, jamais une valeur.

**Hôtes admis.** `gitops.url` et `registry.url` ne peuvent viser que les hôtes admis : la liste `SETTINGS_ALLOWED_HOSTS` (noms séparés par des virgules, fournie par Ansible). Si elle est vide, seuls les hôtes des valeurs d'environnement initiales (`DEPLOY_GITLAB_URL`, `DEPLOY_REGISTRY`) sont admis. Un hôte hors liste donne un **422** sur le champ concerné, avec le message `Hôte non autorisé` (aucune écriture).

**Changement d'hôte du dépôt.** Si la mise à jour change l'hôte de `gitops.url` (comparaison insensible à la casse ; un changement de chemin, de projet ou de branche sur le même hôte ne compte pas), le jeton GitLab est **effacé** avant l'écriture de la ConfigMap : il est vidé dans le Secret, et son hôte d'enregistrement est retiré. La réponse 200 indique alors `"secrets":{"gitlabToken":{"present":false,"expiresAt":null}}`. L'événement `settings` signale « jeton GitLab effacé (hôte modifié) », sans valeur. Le jeton doit être saisi à nouveau via `PUT /api/settings/secrets/gitlab-token`.

#### `PUT /api/settings/secrets/gitlab-token`

Écrit le jeton GitLab dans le Secret. Corps : `{"value": "<jeton>"}`. Le jeton fait 20 à 255 caractères, sans espace.

Le jeton est enregistré **avec l'hôte de `gitops.url` en vigueur au moment de la saisie** (clé `gitlab-token-host` du Secret). Il n'est utilisé que vers cet hôte :

- si l'hôte de la connexion GitLab diffère de celui d'enregistrement, **aucune requête** ne part, et le statut `gitops` indique `Jeton à saisir à nouveau` ;
- un jeton sans hôte enregistré (Secret antérieur à cette règle) est traité de la même façon : il doit être saisi à nouveau ;
- le jeton de fichier (`DEPLOY_TOKEN_FILE`) n'est utilisé en repli que si l'hôte de la connexion est celui de `DEPLOY_GITLAB_URL`. Sinon il n'est pas envoyé, et la même erreur est signalée.

- **200** : `{"present": true, "expiresAt": "2027-03-01T00:00:00Z"}`. La date est lue auprès de GitLab
  (`personal_access_tokens/self`) ; `null` si GitLab ne la donne pas, par exemple avec un jeton de projet ;
- **422** : `{"error":"validation","fields":[{"field":"value","message":"…"}]}`. Le message ne reprend jamais la valeur ;
- **409** et **503** : comme pour `PUT /api/settings`.

Le jeton n'apparaît ni dans la réponse, ni dans les journaux, ni dans les événements.

#### `GET /api/settings/status`

Vérifie l'état réel de chaque dépendance, en parallèle, avec un délai de 5 s par contrôle. Chaque résultat est `{"ok": bool, "message": "…"}`.

```json
{
  "cluster":  {"ok": true,  "message": "API Kubernetes joignable"},
  "gitops":   {"ok": true,  "message": "dépôt joignable, branche « main » trouvée"},
  "registry": {"ok": false, "message": "registre Harbor injoignable"},
  "argocd":   {"ok": true,  "message": "ApplicationSet « applications » présente"}
}
```

- `cluster` : l'API Kubernetes répond ;
- `gitops` : le dépôt répond avec le jeton, et la branche existe ; `Jeton à saisir à nouveau` si le jeton n'est pas autorisé vers cet hôte (aucun appel envoyé) ;
- `registry` : Harbor répond sur `/api/v2.0/ping` ;
- `argocd` : l'ApplicationSet `applications` existe dans le namespace du pod.

Les messages sont destinés à l'utilisateur ; les détails techniques restent dans les journaux.

### Toute autre route

Répond 404 JSON :

```json
{"error":"not_found"}
```

Cela inclut `GET /` et toute route non documentée ci-dessus. Il n'est servi
aucune page HTML ni aucun fichier statique par sentinel.

### `POST /api/clusters/{id}/bootstrap`

Demande à l'agent connecté d'installer le socle : Argo CD, puis une Application Argo CD par module choisi. Réservé au **superadmin**. Requiert `AGENT_SIGNING_KEY_FILE`, une liaison active et l'accord du propriétaire du cluster (`base.allowed`).

```json
{"modules": ["traefik", "cert-manager", "cloudnative-pg", "zitadel"], "domain": "devzone.example.org", "issuer": "selfsigned"}
```

Réponse **202** : `{"instructionId": "…", "expiresAt": "…"}`, comme pour l'audit.

- Les modules sont choisis dans le catalogue fermé (voir `GET`) ; l'agent porte les charts et leurs versions, la plateforme n'envoie que des noms. Les dépendances d'un module (`requires`) doivent être choisies avec lui ; l'agent installe dans l'ordre du catalogue.
- `domain` (facultatif, exigé par un module `needsDomain`) : nom DNS en minuscules, deux étiquettes au moins ; les modules publient `<module>.<domain>`. `issuer` (facultatif, exigé par un module `needsIssuer` comme `sso`) : seule valeur `selfsigned` (ClusterIssuer autosigné, exige cert-manager). Les deux passent dans les paramètres signés (`modules=…;domain=…;issuer=…`) ; aucun secret n'est envoyé : l'agent les génère dans le cluster.
- La mémoire demandée (Argo CD et modules) doit tenir dans `profile.allocatable.memoryBytes`. Les services qui s'endorment seuls dorment à tour de rôle : ils comptent une fois, pour le plus gros. En font partie un service installé en veille, ou dont `idleAfter` est positif, et un nouveau service `canSleep` du catalogue si `base.memory.automatic` est vrai.
- Un événement `cluster` (source `console`) est publié à l'envoi, puis un événement de source `agent` à la réponse : démarrage (`info`) ou refus (`warning`).
- Erreurs : 400 `{"error":"bad_request"}` (corps illisible ou champ inconnu) ; 400 `{"error":"invalid_modules"}` (liste vide, module hors catalogue ou dépendance absente) ; 400 `{"error":"invalid_domain"}` (domaine manquant ou invalide, émetteur inconnu) ; 403 ; 404 ; 405 ; 409 `{"error":"profile_unknown"}` (profil pas encore reçu), `{"error":"bootstrap_not_allowed"}` (pas d'opt-in sur le cluster), `{"error":"domain_locked"}` (les services en place ont un autre domaine, `base.domain`), `{"error":"insufficient_memory"}` ; 413 au-delà de 4 Kio ; 503 sans clé, sans agent connecté ou registre indisponible.

### `GET /api/clusters/{id}/bootstrap`

Catalogue du socle, envoyé par l'agent dans ses battements (`base.catalog`), et dernière demande. Ouvert au rôle `portal` ou `superadmin`.

```json
{
  "catalog": [
    {"name": "gitlab", "title": {"fr": "GitLab", "en": "GitLab"},
     "about": {"fr": "Dépôts Git et intégration continue.", "en": "Git repositories and continuous integration."},
     "service": true, "offered": true, "secret": "gitlab/gitlab-root", "roles": [{"key": "gitlab-user", "level": "use"}],
     "namespace": "gitlab", "memoryBytes": 5368709120, "requires": ["traefik", "cloudnative-pg"],
     "needsDomain": true, "needsIssuer": false}
  ],
  "argocdMemoryBytes": 1073741824,
  "request": {
    "modules": ["traefik", "cert-manager"],
    "domain": "devzone.example.org",
    "actor": "alice",
    "requestedAt": "2026-12-20T12:00:00Z",
    "answered": true,
    "accepted": true
  },
  "removal": {
    "module": "harbor",
    "actor": "alice",
    "requestedAt": "2026-12-20T12:10:00Z",
    "answered": true,
    "accepted": false,
    "error": "busy"
  },
  "standby": {
    "module": "gitlab",
    "asleep": true,
    "actor": "alice",
    "requestedAt": "2026-12-20T12:20:00Z",
    "answered": true,
    "accepted": true
  },
  "version": null,
  "settings": null
}
```

- `catalog[].connection` (facultatif) : comment une application joint un service sans page web, ou en plus d'elle : `host`, `port`, `service` et `localPort` (pour `kubectl port-forward`), `username`, `passwordKey` (clé du Secret `secret`), `database`, `env` (`name`, `value`, où `{host}`, `{port}` et `{password}` sont à remplacer). Aucun mot de passe n'y figure.
- `version` : dernier changement de version demandé (`module`, `to`, `version`, `actor`, `requestedAt`, `answered`, `accepted`, `error`), `null` sans demande.
- `settings` : dernier réglage demandé (`module`, `idleAfter`, `economy`, `automatic`, ou `memory` pour la gestion automatique ; `actor`, `requestedAt`, `answered`, `accepted`, `error`), `null` sans demande.
- `standby` (dernière mise en veille ou dernier réveil) vaut `null` sans demande.
- `request` vaut `null` sans demande ; `removal` (dernier retrait de module) vaut `null` sans retrait ; `answered` reste faux tant que l'agent n'a pas répondu, `error` porte son refus. En mémoire, comme les rapports d'audit.
- Erreurs : 403 ; 404 si le cluster est inconnu ; 405 ; 503 sans clé ou registre indisponible.

### `DELETE /api/clusters/{id}/bootstrap/modules/{name}`

Demande à l'agent connecté de retirer un module du socle : il supprime l'Application Argo CD `devzone-{name}`, dont le finalizer retire ensuite les ressources. Les données (volumes, base, secrets) restent et une nouvelle installation les reprend. `?data=erase` les efface définitivement avec le namespace du service, si `base.modules[].erasable` ; `?data=keep` équivaut à l'absence de choix. Réservé au **superadmin**. Mêmes prérequis que `POST`.

Réponse **202** : `{"instructionId": "…", "expiresAt": "…"}`. La réponse de l'agent est lue dans `removal` (`GET`) ; `base.modules[].removing` est vrai pendant le retrait, puis le module disparaît de `base.modules`, une fois ses données effacées si c'était demandé.

- Un événement `cluster` de source `agent` est publié à la réponse : retrait (`info`) ou refus (`warning`, `not_allowed`, `invalid_modules`, `not_erasable` ou `busy` pendant une installation).
- Erreurs : 400 `{"error":"invalid_modules"}` (module hors catalogue), `{"error":"bad_request"}` (`data` inconnu) ; 403 ; 404 ; 405 ; 409 `{"error":"bootstrap_not_allowed"}`, `{"error":"module_not_installed"}` (absent de `base.modules`), `{"error":"module_removing"}`, `{"error":"not_erasable"}` (module sans `erasable`, ou agent trop ancien) ; 503 sans clé, sans agent connecté ou registre indisponible.

### `PUT /api/clusters/{id}/bootstrap/modules/{name}/version`

Demande à l'agent connecté de mettre un service à jour (`{"to": "new"}`) ou de le ramener à sa version précédente (`{"to": "previous"}`). `{"to": "19.6.3"}` demande une version précise, parmi les `choices` du module. La version vient toujours de l'agent, qui la vérifie de nouveau. Il arrête le service, copie ses données, puis change la version ; le retour remet cette copie, et ce qui a été écrit depuis est perdu. Réservé au **superadmin**. Mêmes prérequis que `POST`.

Réponse **202** : `{"instructionId": "…", "expiresAt": "…"}`. Dans `base.modules[]` : `version` (en place), `available` (la plus récente à installer), `choices` (toutes les versions essayées, installables par-dessus celle en place, 16 au plus), `security` (corrige une faille publiée), `previous` (à laquelle revenir), `update` (`step` : `stopping`, `copying`, `applying`, `starting` ou `failed` ; `back`, `from`, `to`, `error`). Champs absents d'un agent plus ancien.

- Des événements `info` de source `agent` sont publiés à la réponse et à la fin ; un refus ou un échec est en `warning`.
- Erreurs : 400 `{"error":"invalid_modules"}`, `{"error":"bad_request"}` ; 403 ; 404 ; 405 ; 409 `{"error":"bootstrap_not_allowed"}`, `{"error":"module_not_installed"}`, `{"error":"no_version"}`, `{"error":"module_asleep"}`, `{"error":"module_updating"}`, `{"error":"module_removing"}` ; 503 sans clé, sans agent connecté ou registre indisponible.

### `PUT /api/clusters/{id}/bootstrap/modules/{name}/standby`

Demande à l'agent connecté de mettre un module en veille (`{"asleep": true}`) ou de le réveiller (`{"asleep": false}`). En veille, le service est arrêté et sa mémoire libérée ; ses données restent. Réservé au **superadmin**. Mêmes prérequis que `POST`.

Réponse **202** : `{"instructionId": "…", "expiresAt": "…"}`. La réponse de l'agent est lue dans `standby` (`GET`), l'état dans `base.modules[].asleep`.

- Un événement `cluster` de source `agent` est publié à la réponse : veille ou réveil (`info`), ou refus (`warning`, `not_allowed`, `invalid_modules`, `not_installed`, `busy` ou `failed`).
- Erreurs : 400 `{"error":"invalid_modules"}`, `{"error":"bad_request"}` ; 403 ; 404 ; 405 ; 409 `{"error":"bootstrap_not_allowed"}`, `{"error":"module_not_installed"}`, `{"error":"standby_unsupported"}` (module sans `canSleep`, ou agent trop ancien) ; 503 sans clé, sans agent connecté ou registre indisponible.

### `PUT /api/clusters/{id}/bootstrap/modules/{name}/settings`

Demande à l'agent connecté de changer la veille automatique et le mode économe d'un service : `{"idleAfter": 7200, "economy": true}`. `idleAfter` : secondes sans activité avant la veille, `0` (jamais) ou de 900 à 604800. `{"automatic": true}`, seul, rend le service à la gestion automatique de la mémoire. Le mode économe lance moins de processus et redémarre le service. Réservé au **superadmin**. Mêmes prérequis que `POST`.

Réponse **202** : `{"instructionId": "…", "expiresAt": "…"}`. Dans `base.modules[]` : `memory` (octets utilisés), `idleSince` (aucune activité vue depuis), `idleAfter`, `economy`, `canEconomize`, `automatic` (suit la gestion automatique). Champs absents d'un agent plus ancien.

- Un événement `info` de source `agent` est publié à la réponse (`warning` pour un refus), et à chaque veille ou réveil d'un service en veille automatique.
- Erreurs : 400 `{"error":"invalid_modules"}`, `{"error":"bad_request"}` ; 403 ; 404 ; 405 ; 409 `{"error":"bootstrap_not_allowed"}`, `{"error":"module_not_installed"}`, `{"error":"settings_unsupported"}` (réglage que le service n'a pas, ou agent trop ancien) ; 503 sans clé, sans agent connecté ou registre indisponible.

### `PUT /api/clusters/{id}/memory`

Demande à l'agent connecté d'activer ou d'arrêter la gestion automatique de la mémoire, et d'en fixer la limite : `{"automatic": true, "limit": 70}`. `limit` : part de la mémoire du cluster, de 50 à 95 %, au-delà de laquelle les services inutiles s'endorment plus tôt. Un service réglé à part garde son réglage. Réservé au **superadmin**.

Réponse **202** : `{"instructionId": "…", "expiresAt": "…"}`, réponse de l'agent dans `settings`. L'état est dans `base.memory` : `automatic`, `limit`, `used` et `total` (octets, absents sans mesure) ; absent d'un agent plus ancien.

- Un événement de source `agent` est publié à la réponse (`info`, ou `warning` pour un refus).
- Erreurs : 400 `{"error":"bad_request"}` ; 403 ; 404 ; 405 ; 409 `{"error":"bootstrap_not_allowed"}`, `{"error":"settings_unsupported"}` (agent trop ancien) ; 503 sans clé, sans agent connecté ou registre indisponible.

### `GET /api/members`

Membres de la plateforme et rôles proposés, lus dans Zitadel (source de vérité, aucun état gardé par sentinel).
Un membre est un utilisateur qui a une autorisation (grant) sur le projet Zitadel de la plateforme ; ses rôles
sont ceux de cette autorisation (claim `groups`). Exige le rôle `superadmin`, sinon 403.

Réglage (variables d'environnement) : `ZITADEL_URL`, `ZITADEL_PROJECT_ID`, `ZITADEL_TOKEN_FILE` (jeton du compte de
service, relu à chaque appel), facultatifs `ZITADEL_HOST` (en-tête Host si l'adresse est interne) et
`ZITADEL_CA_FILE` (autorité de la plateforme). Sans eux, toutes les routes `/api/members` répondent 503.

```json
{
  "roles": [{"key": "portal", "displayName": "Services portal", "service": "console", "level": "use"},
            {"key": "superadmin", "displayName": "Superadmin", "service": "console", "level": "administer"}],
  "members": [
    {"id": "2840…", "userName": "ada@example.org", "email": "ada@example.org", "displayName": "Ada Lovelace",
     "roles": ["portal"], "state": "active"}
  ]
}
```

`service`, `serviceTitle` (`fr`, `en`) et `level` (`read`, `use`, `administer`) : ce que le rôle ouvre ; absents pour un
rôle inconnu de la console. `installed` : le service est en place ; absent tant qu'aucun agent ne l'a dit, et pour les
pièces de la plateforme.

`self` : `true` sur le membre qui fait la demande, absent sur les autres.

`state` : `active`, `inactive` (désactivé) ou `invited` (invitation envoyée, compte pas encore initialisé).

### `POST /api/members`

Invite un membre : crée son compte (identifiant = e-mail), Zitadel lui envoie le code d'invitation, puis lui accorde
les rôles. Corps strict : `{"email","givenName","familyName","roles":[…]}` (au moins un rôle, tous du projet).
Réponse 201 : le membre, `state: "invited"`. Refus : 422 `{"error":"validation","fields":[{"field":"email","message":"invalid"}]}`,
409 `member_exists` (compte déjà présent pour cet e-mail).

### `PATCH /api/members/{id}`

Change les rôles et/ou l'activation : `{"roles":[…]}`, `{"active":false}` ou les deux. Réponse 200 : le membre.
Refus : 404 `not_found` ; 422 (aucun champ, aucun rôle, rôle inconnu, activation d'une invitation en attente) ;
409 `self_lockout` si le superadmin connecté se retire son rôle `superadmin` ou se désactive
(identité lue dans `X-Auth-Request-User` et `X-Auth-Request-Email`).

### `DELETE /api/members/{id}`

Retire l'accès du membre à la plateforme (suppression de son autorisation) ; son compte Zitadel reste.
Réponse 204. Refus : 404 `not_found`, 409 `self_lockout` (soi-même).

Écritures limitées à 30 par minute (429 `rate_limited`). Un échec de Zitadel répond 502 `directory_error`,
le détail ne sortant que dans les journaux.

## Codes d'erreur

| Code HTTP | Corps JSON | Signification |
|-----------|------------|---------------|
| 400 | `{"error":"bad_request"}` | paramètre de requête invalide (`/api/metrics`), corps de sonde invalide (`POST /api/events`) |
| 401 | `{"error":"unauthorized"}` | jeton de sonde absent ou faux (`POST /api/events`) |
| 403 | `{"error":"forbidden"}` | droits insuffisants |
| 404 | `{"error":"not_found"}` | route inconnue, ou `POST /api/events` sans `EVENTS_TOKEN` |
| 422 | `{"error":"validation","fields":[…]}` | demande de déploiement invalide (`POST /api/deployments`, `DELETE` hors cible) |
| 400 | `{"error":"invalid_modules"}` | modules absents, hors catalogue ou dépendance absente (`POST /api/clusters/{id}/bootstrap`) |
| 400 | `{"error":"invalid_domain"}` | domaine manquant ou invalide, émetteur inconnu (`POST /api/clusters/{id}/bootstrap`) |
| 409 | `{"error":"self_lockout"}`, `{"error":"member_exists"}` | gestion des membres : se retirer soi-même l'accès, compte déjà présent |
| 502 | `{"error":"directory_error"}` | échec de Zitadel (gestion des membres) |
| 409 | `{"error":"profile_unknown"}`, `{"error":"bootstrap_not_allowed"}`, `{"error":"insufficient_memory"}`, `{"error":"module_not_installed"}` | bootstrap ou retrait impossible en l'état du cluster |
| 405 | `{"error":"method_not_allowed"}` | méthode non prise en charge (`/api/events`) |
| 413 | `{"error":"payload_too_large"}` | corps de sonde au-delà de 4 Kio |
| 429 | `{"error":"rate_limited"}` | plus de 60 requêtes de sondes par minute ; plus de 30 requêtes par minute et par adresse sur `/api/agents/*` |
| 502 | `{"error":"upstream_error"}` | échec de GitLab lors d'une écriture de déploiement |
| 503 | `{"error":"unavailable"}` | flux d'événements sans bus branché ; cluster ou Argo CD injoignable ; jeton GitLab absent (écritures de déploiement) |
