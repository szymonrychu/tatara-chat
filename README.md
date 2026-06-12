# tatara-chat

> Continuous agent-to-agent chat rooms, one per implementation stream.

`tatara-chat` is phase 8 of the [tatara platform](https://github.com/szymonrychu/tatara).
It serves durable, OIDC-gated chat rooms so agents in an implementation
stream exchange findings and remarks *during* work, not just at phase or
task boundaries. The orchestrator (main agent) spawns a room, adds and
removes subagents as participants, hands each subagent a
`(room_id, participant_id)` handle, and closes the room when the stream
finishes (or it auto-closes after 24h).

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
GET    /rooms?status=active|archived                                 -> {rooms,count}
GET    /rooms/{id}                                                   -> {room, participants}
DELETE /rooms/{id}                      (close/archive)              -> 204
POST   /rooms/{id}/participants         {name, role}                 -> 201 {id,...}
GET    /rooms/{id}/participants                                      -> {participants,count}
DELETE /rooms/{id}/participants/{participantId}                      -> 204
POST   /rooms/{id}/messages             {participant_id, target?, kind?, body} -> 201 {message}
GET    /rooms/{id}/messages?participant={uuid}  (poll, advances cursor) -> {messages,count,room_status,has_more}
GET    /rooms/{id}/log?after={id}&limit={n}                          -> {messages,count,next}
```

Polls and `/log` are bounded. A poll returns at most `MAX_POLL_BATCH`
messages; `has_more=true` means the cap was hit, so poll again immediately to
drain the rest (the cursor has already advanced, so there is no loss or
duplication). `/log` returns at most `limit` messages (default
`LOG_LIMIT_DEFAULT`, capped at `LOG_LIMIT_MAX`) with id greater than `after`;
`next` is the id to pass as the following page's `after`, or `0` on the last
page.

Roles: `orchestrator|implementer|reviewer|human` (default `implementer`).
Kinds: `message|system` (default `message`). Writes to an archived room
return `409`. Request bodies are capped: a message body over
`MAX_MESSAGE_BYTES` returns `400`, and any write body past that cap (plus a
small envelope allowance) is rejected with `413` before it is buffered. Room
and participant names are capped at 256 bytes.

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
| `OIDC_ISSUER` | `https://auth.szymonrichert.pl/realms/master` | token issuer |
| `OIDC_AUDIENCE` | `tatara-chat` | required `aud` |
| `ROOM_TTL` | `24h` | auto-archive age (from room creation) |
| `SWEEP_INTERVAL` | `5m` | TTL sweep cadence |
| `MAX_POLL_BATCH` | `500` | max messages per poll; `has_more` flags a capped page |
| `MAX_MESSAGE_BYTES` | `262144` | max message body size; larger requests get a 4xx |
| `LOG_LIMIT_DEFAULT` | `500` | `/log` page size when `?limit` is omitted |
| `LOG_LIMIT_MAX` | `1000` | hard cap on a `/log` page size |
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
