# MEMORY.md - tatara-chat

Append-only log of non-obvious decisions and dead-ends. Newest first.
Format: `YYYY-MM-DD - decision/finding`

---

- 2026-06-14 - **Instrumentation gap audit (rule #13/#12).** Pre-existing coverage was already good: http_requests_total/http_request_duration_seconds/http_in_flight (route-pattern labels, middleware), chat_rooms_total, chat_participants_total, chat_messages_total, chat_polls_total, chat_poll_waits_total, chat_active_rooms; /metrics exposed. Gaps filled: (1) chat_errors_total{op} for the "can fail" rule - every handler 500 path and every sweeper failure now increments it (op consts in chat/metrics.go, pre-initialized to zero); the existing http status counter only told you a 500 happened, not which store op. (2) chat_auth_rejections_total{reason} in new auth/metrics.go - Middleware now takes a nil-safe *auth.Metrics (reasons missing_token|invalid_scheme|invalid_token), wired in app.go via auth.NewMetrics(reg). (3) rule #12 per-business-action INFO logs: Handler gained a logger; create/archive room, join/leave participant, send message log action+resource_id+user(sub)+request_id on success (reads rely on the AccessLog middleware). request_id is read off the response header X-Request-Id (the RequestID middleware stamps it before the handler runs) so chat does not import httpapi; user comes from auth.ClaimsFromContext. NewHandler/auth.Middleware signatures changed (logger + metrics params) - test call sites updated. KISS: no separate store-error histogram (durations already covered by http_request_duration_seconds); no metric for 4xx validation rejections (those are client errors, counted by http_requests_total{status}).

- 2026-06-13 - **NetworkPolicy is opt-in and port-based, not selector-based
  (issue #7).** `networkPolicy.enabled` (default false) so no live deploy breaks
  until the operator enables and verifies. Rules are port-only, no
  namespace/pod selectors, to stay cluster-agnostic: ingress allows just the
  `http` named container port from any source (the ingress controller and
  Prometheus namespaces are cluster-specific); egress is restricted to DNS
  (53 udp/tcp), Postgres (5432), and HTTPS (443, for the OIDC issuer). No lists
  in values.yaml (rule 6): the rule set is fixed in the template, only the
  toggle is configurable. Known gap (rule 4): an in-cluster OTLP collector on a
  non-443 port would be blocked by the egress rules; `otlpEndpoint` defaults
  empty so this is inert, but enabling the policy alongside a plaintext OTLP
  endpoint needs an extra egress port. Postgres port hardcoded 5432 (cnpg
  default).
- 2026-06-13 - **Long-poll is handler-side re-polling, not LISTEN/NOTIFY (issue
  #17).** `GET /rooms/{id}/messages` takes optional `?wait={dur}`; when the
  immediate poll is empty the handler re-polls `store.Poll` every
  `POLL_WAIT_INTERVAL` (1s) until a visible message arrives, the wait elapses,
  or the request context is cancelled, then returns (possibly empty, still 200).
  `wait` is clamped to `MAX_POLL_WAIT` (30s; `0` disables long-poll). Chose a
  re-poll loop over Postgres LISTEN/NOTIFY: NOTIFY needs a dedicated pinned
  connection that `database/sql` does not expose cleanly, far more complex for an
  agent-chat traffic profile (KISS, rule 4). Between ticks no DB connection is
  held and an empty poll never advances the cursor, so re-polling is loss-free.
  Store.Poll is unchanged; the blocking loop lives in the Handler because it is
  an HTTP concern (uses the request context for client-disconnect/shutdown).
  Tradeoff: a blocking request can delay `http.Server.Shutdown` by up to
  `MAX_POLL_WAIT`, within the 30s shutdown budget. New metric
  `chat_poll_waits_total{outcome=immediate|hit|timeout|cancel}`.
- 2026-06-13 - **Write inputs bounded app-side, not via DB CHECK (issue #15).**
  `MAX_MESSAGE_BYTES` (16384) caps message `body`; `MAX_NAME_LEN` (256) caps
  room/participant `name`. Enforced in the handler with explicit `len(s)` byte
  checks (400 + standard envelope) plus an `http.MaxBytesReader` wrap sized at
  `cap + 1024` (bodyMargin) so a payload far over the cap is dropped before full
  buffering. No DB `CHECK` constraint: app-level keeps the limit configurable
  without a migration (issue out-of-scope, accepted). The 1024 margin covers the
  JSON envelope and the other small fields, so a legit at-limit field still
  decodes; it also bounds `created_by` (no explicit check, out of issue scope)
  at `MAX_NAME_LEN + 1024`. Limits live on the Handler via `chat.WriteLimits`,
  mirroring the read-side `chat.Limits` on the Store.
- 2026-06-12 - **TTL is idle-based, not age-from-creation (issue #3).** Rooms
  carry `last_activity_at` (migration 0002, backfilled from message timestamps);
  AddMessage bumps it in the same statement via a data-modifying CTE (INSERT
  into chat_messages + UPDATE chat_rooms, atomic, no extra round-trip).
  ArchiveExpired archives when `last_activity_at` is older than ROOM_TTL, so an
  actively-used room is never severed mid-conversation. Optional absolute cap
  `ROOM_MAX_AGE` (env, 0=disabled) also archives rooms older than N from
  creation regardless of activity, guarding against zombie rooms held open by a
  stuck poller. System notice reworded to "room auto-archived after inactivity".
- 2026-06-13 - **Archived rooms purged after retention (issue #19).** Same
  sweeper tick that archives also hard-deletes archived rooms whose
  `last_activity_at` is older than `ROOM_RETENTION` (env, default 720h/30d,
  0=disabled), bounding unbounded DB growth. Keyed on `last_activity_at`, not a
  new `archived_at` column: an archived room never gets new activity so that
  column is already frozen at "archived around then", and the existing
  `(status, last_activity_at)` index serves the DELETE predicate. ON DELETE
  CASCADE drops the room's messages and participants. Default is non-zero so
  growth is bounded out of the box; raise or set 0 to keep history longer.
- 2026-06-12 - **Poll/Log paginated (issue #1).** Poll caps the raw fetch at
  `MAX_POLL_BATCH` via SQL LIMIT (before filterVisible) and returns `has_more =
  (rows == cap)`. has_more is derived from `len == cap` rather than fetching
  cap+1, so a backlog that is an exact multiple of the cap costs one extra empty
  poll - accepted for simplicity; no loss or duplication either way since the
  cursor advances to the last fetched id. Log takes `?after&limit` (limit
  defaults to `LOG_LIMIT_DEFAULT`, clamped to `LOG_LIMIT_MAX`) and returns
  `next` (0 on the last page). Limits live on the Store via `chat.Limits`.
- 2026-06-05 - **Task 17 shipped.** Helm chart at charts/tatara-chat; single cnpg `cluster` subchart (alias postgres); no secret.yaml (no app secret needed - OIDC verify only); no networkpolicy (MVP deferral per ROADMAP); PG_DSN projected via secretKeyRef from cnpg-generated app secret; envFrom ConfigMap only; cluster-agnostic (imagePullSecrets [], ingress.enabled false, no storageClass/affinity); Chart.lock committed, tgz gitignored per tatara-chat .gitignore pattern.
- 2026-06-05 - **AddMessage room-status check is non-transactional (benign TOCTOU).**
  AddMessage reads room status via GetRoom then inserts; a concurrent archive
  between the two can let one straggler message into a just-archived room. Window
  is tiny and harmless (the recipient still sees it; further sends are rejected).
  Not worth a serializable tx. Documented per rule 4.
- 2026-06-05 - **chat_messages.target_id uses ON DELETE SET NULL (latent).** If a
  target participant were ever HARD-deleted, its DMs would silently become global
  (target NULL = visible to all). Participants are only soft-deleted (left_at)
  today, so this cannot fire; revisit only if hard-delete is introduced.
- 2026-06-05 - **Task 6 shipped.** AddParticipant/GetParticipant/RemoveParticipant/ListParticipants in store.go; ListParticipants returns all (including left), GetParticipant active-only - intentional asymmetry per spec; last_seen_id bootstrapped to room max message id at join time.
- 2026-06-05 - **Task 5 shipped.** Store struct + NewStore + rooms CRUD (CreateRoom, GetRoom, ListRooms, ArchiveRoom) in internal/chat/store.go; TestRoomLifecycle integration test green.
- 2026-06-05 - **Phase 8 init.** Service mirrors tatara-memory conventions
  (database/sql + pgx stdlib, embedded-SQL Migrate, internal/auth OIDC,
  internal/obs). Chat domain adapted from spellslinger-reveries; participant
  identity is a server-generated UUID (not a caller-chosen name); messages
  carry nullable author_id so TTL/system notices need no synthetic
  participant. Spec: docs/superpowers/specs/2026-06-05-tatara-chat-design.md
  in the parent tatara repo.
