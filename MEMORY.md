# MEMORY.md - tatara-chat

Append-only log of non-obvious decisions and dead-ends. Newest first.
Format: `YYYY-MM-DD - decision/finding`

---

- 2026-06-12 - **Request body limits (issue #4).** All write handlers wrap
  `r.Body` in `http.MaxBytesReader` via the shared `decodeJSON` helper, capped at
  `MAX_MESSAGE_BYTES` (default 256 KiB) plus a 4 KiB envelope headroom for the
  surrounding JSON. Over-limit reader trips return `413`; an explicit
  `len(body) > MAX_MESSAGE_BYTES` check returns `400` with the standard envelope;
  names/`created_by` capped at 256 bytes. Two-tier (reader cap > message cap) so
  a body exactly at the cap is not rejected by the reader. Skipped the optional
  DB-level `CHECK (length(body) <= N)`: the app cap is configurable while a DB
  CHECK is fixed, so the two could conflict (raising `MAX_MESSAGE_BYTES` above the
  DB ceiling would make valid messages fail at insert) - the app-level cap is the
  real defense and avoids that foot-gun plus an idempotent-ALTER migration.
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
