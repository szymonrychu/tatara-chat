# MEMORY.md - tatara-chat

Append-only log of non-obvious decisions and dead-ends. Newest first.
Format: `YYYY-MM-DD - decision/finding`

---

- 2026-06-05 - **Task 6 shipped.** AddParticipant/GetParticipant/RemoveParticipant/ListParticipants in store.go; ListParticipants returns all (including left), GetParticipant active-only - intentional asymmetry per spec; last_seen_id bootstrapped to room max message id at join time.
- 2026-06-05 - **Task 5 shipped.** Store struct + NewStore + rooms CRUD (CreateRoom, GetRoom, ListRooms, ArchiveRoom) in internal/chat/store.go; TestRoomLifecycle integration test green.
- 2026-06-05 - **Phase 8 init.** Service mirrors tatara-memory conventions
  (database/sql + pgx stdlib, embedded-SQL Migrate, internal/auth OIDC,
  internal/obs). Chat domain adapted from spellslinger-reveries; participant
  identity is a server-generated UUID (not a caller-chosen name); messages
  carry nullable author_id so TTL/system notices need no synthetic
  participant. Spec: docs/superpowers/specs/2026-06-05-tatara-chat-design.md
  in the parent tatara repo.
