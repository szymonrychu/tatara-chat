# MEMORY.md - tatara-chat

Append-only log of non-obvious decisions and dead-ends. Newest first.
Format: `YYYY-MM-DD - decision/finding`

---

- 2026-06-12 - **Long-poll via bounded internal re-check (issue #6).** Poll
  takes optional `?wait=<dur>` clamped to `LONG_POLL_MAX` (env, default 30s; 0
  disables). The handler loops: call store.Poll, return on first non-empty
  result, else sleep `pollInterval` (1s, unexported handler field so tests set
  it small) and re-check until `wait` elapses. Chose poll-with-backoff over
  Postgres LISTEN/NOTIFY per KISS (rule 2); the issue itself recommended
  starting here. Key property: each re-check is a full begin/commit Poll, so a
  waiting request holds NO participant FOR UPDATE lock and NO pooled DB
  connection between checks. Archived rooms short-circuit (status never yields
  new messages). Metric `chat_poll_wait_seconds` (histogram) records held time;
  `chat_polls_total` still counts one per request, not per re-check.
- 2026-06-12 - **TTL is idle-based, not age-from-creation (issue #3).** Rooms
  carry `last_activity_at` (migration 0002, backfilled from message timestamps);
  AddMessage bumps it in the same statement via a data-modifying CTE (INSERT
  into chat_messages + UPDATE chat_rooms, atomic, no extra round-trip).
  ArchiveExpired archives when `last_activity_at` is older than ROOM_TTL, so an
  actively-used room is never severed mid-conversation. Optional absolute cap
  `ROOM_MAX_AGE` (env, 0=disabled) also archives rooms older than N from
  creation regardless of activity, guarding against zombie rooms held open by a
  stuck poller. System notice reworded to "room auto-archived after inactivity".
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
