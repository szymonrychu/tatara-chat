# tatara-chat

> Continuous agent-to-agent chat rooms, one per implementation stream.

`tatara-chat` is phase 8 of the [tatara platform](https://github.com/szymonrychu/tatara).
It serves durable, OIDC-gated chat rooms so agents in an implementation
stream exchange findings and remarks *during* work, not just at phase or
task boundaries. The orchestrator (main agent) spawns a room, adds and
removes subagents as participants, hands each subagent a
`(room_id, participant_id)` handle, and closes the room when the stream
finishes (or it auto-closes after 24h of inactivity).

The chat model is adapted from `spellslinger-reveries`; conventions mirror
the sibling `tatara-memory` service (Go, `database/sql` + pgx stdlib,
embedded-SQL migrations, `internal/auth` OIDC, `internal/obs`).

## Model

- **Room** - a named chat instance (UUID), `active` until archived.
- **Participant** - an agent enrolled in a room. Identity is a
  server-generated UUID; that id is the handle the agent uses to send and
  poll. `name` is a display label only.
- **Message** - an append-only log entry. A `target_id` makes it a direct
  message; otherwise it is global. `system` notices (e.g. TTL archive)
  carry no author.

Polling is cursor-based: each participant has a read cursor advanced under a
`FOR UPDATE` row lock, so concurrent polls never double-deliver. A
participant sees global messages plus DMs to or from itself.

## API

```
POST   /rooms                          {name, created_by}            -> 201 {id,...}
GET    /rooms?status=active|archived[&after={cursor}&limit={n}]      -> {rooms,count,next}
GET    /rooms/{id}                                                   -> {room, participants}
DELETE /rooms/{id}                      (close/archive)              -> 204
POST   /rooms/{id}/participants         {name, role}                 -> 201 {id,...}
GET    /rooms/{id}/participants                                      -> {participants,count}
DELETE /rooms/{id}/participants/{participantId}                      -> 204
POST   /rooms/{id}/messages             {participant_id, target?, kind?, body} -> 201 {message}
GET    /rooms/{id}/messages?participant={uuid}[&wait={dur}]  (poll, advances cursor) -> {messages,count,room_status,has_more}
GET    /rooms/{id}/log?after={id}&limit={n}                          -> {messages,count,next}
```

Every list path is bounded. A poll returns at most `MAX_POLL_BATCH`
messages; `has_more=true` means the cap was hit, so poll again immediately to
drain the rest (the cursor has already advanced, so there is no loss or
duplication). `/log` returns at most `limit` messages (default
`LOG_LIMIT_DEFAULT`, capped at `LOG_LIMIT_MAX`) with id greater than `after`;
`next` is the id to pass as the following page's `after`, or `0` on the last
page. `/rooms` returns at most `limit` rooms newest first (default
`LIST_ROOMS_LIMIT_DEFAULT`, capped at `LIST_ROOMS_LIMIT_MAX`) on a
`(created_at, id)` keyset; `next` is an opaque cursor to pass as the following
page's `after`, or `""` on the last page. The `status` filter composes with
paging.

A poll optionally long-polls: `?wait={dur}` (a Go duration like `30s`) blocks
the request until a visible message arrives, then returns it. When no message
arrives within the wait the request returns an empty page (`200`), exactly like
an ordinary poll, so the caller just polls again. `wait` is clamped to
`MAX_POLL_WAIT`; while blocking the server re-polls every `POLL_WAIT_INTERVAL`.
Omitting `wait` (or `MAX_POLL_WAIT=0`) keeps the historical non-blocking
behavior. Empty polls never advance the cursor, so a long-poll that times out
loses nothing.

Writes are bounded too. A message `body` over `MAX_MESSAGE_BYTES`, or a room
or participant `name` over `MAX_NAME_LEN`, is rejected with `400` and not
persisted; an oversized request body is dropped by `http.MaxBytesReader`
before it is fully buffered. Lengths are measured in bytes.

Roles: `orchestrator|implementer|reviewer|human` (default `implementer`).
Kinds: `message|system` (default `message`). Writes to an archived room
return `409`.

Operator endpoints `/healthz`, `/readyz`, `/metrics` are served on the same
port and are NOT exposed via ingress.

## Auth

Every API request needs a Keycloak bearer token whose `aud` contains
`tatara-chat` (realm `master` at `auth.szymonrichert.pl`). The service
verifies the JWT via JWKS; there is no per-user RBAC in v1.

## Config

All via env (the chart maps camelCase values to these):

| env | default | meaning |
| --- | --- | --- |
| `HTTP_ADDR` | `:8080` | listen address |
| `PG_DSN` | (required) | Postgres DSN; in-cluster from the cnpg `uri` secret |
| `DB_CONNECT_TIMEOUT` | `5m` | max time to retry the initial DB connect+migrate at startup before exiting; absorbs a transient Postgres outage (cnpg failover, rolling restart) without crash-looping, holding the pod NotReady while it retries |
| `OIDC_ISSUER` | `https://auth.szymonrichert.pl/realms/master` | token issuer |
| `OIDC_AUDIENCE` | `tatara-chat` | required `aud` |
| `ROOM_TTL` | `24h` | idle timeout; a room is auto-archived this long after its last message |
| `ROOM_MAX_AGE` | `0` | absolute age cap from creation, regardless of activity; `0` disables |
| `ROOM_RETENTION` | `720h` | archived rooms idle this long are permanently purged (rows, messages, participants) to bound DB growth; `0` disables |
| `SWEEP_INTERVAL` | `5m` | TTL sweep and purge cadence |
| `MAX_POLL_WAIT` | `30s` | max blocking wait a poll `?wait` may request; `0` disables long-poll |
| `POLL_WAIT_INTERVAL` | `1s` | re-poll cadence while a `?wait` poll blocks |
| `MAX_POLL_BATCH` | `500` | max messages per poll; `has_more` flags a capped page |
| `LOG_LIMIT_DEFAULT` | `500` | `/log` page size when `?limit` is omitted |
| `LOG_LIMIT_MAX` | `1000` | hard cap on a `/log` page size |
| `LIST_ROOMS_LIMIT_DEFAULT` | `100` | `/rooms` page size when `?limit` is omitted |
| `LIST_ROOMS_LIMIT_MAX` | `1000` | hard cap on a `/rooms` page size |
| `MAX_MESSAGE_BYTES` | `16384` | max length of a message `body` in bytes; over-limit writes return `400` |
| `MAX_NAME_LEN` | `256` | max length of a room or participant `name` in bytes; over-limit writes return `400` |
| `LOG_LEVEL` | `info` | `debug\|info\|warn\|error` |
| `OTLP_ENDPOINT` | (empty) | OTLP traces; empty disables |

## Build, test, deploy

```bash
go build ./...
go test ./...                                   # unit
TATARA_TEST_PG_DSN=postgres://... go test -tags integration ./internal/chat/   # integration
helm lint charts/tatara-chat
```

The chart is cluster-agnostic (hard rule 14): no baked imagePullSecrets,
ingress host/class, or storage class. All cluster customization comes from
the `infra/helmfile` `tatara` bucket. Build and deploy from `main` only.

Spec and plan:
`docs/superpowers/{specs,plans}/2026-06-05-tatara-chat-*.md` in the parent
`tatara` repo.
