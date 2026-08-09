# MEMORY.md - tatara-chat

Append-only log of non-obvious decisions and dead-ends. Newest first.
Format: `YYYY-MM-DD - decision/finding`

---

- 2026-06-28 - **Shipped a per-service PrometheusRule in the chat chart (issue #41, systemic `service-alerting-prometheusrules`) - and found chat was already alerted.** `charts/tatara-chat/templates/prometheusrule.yaml` mirrors the operator chart (`prometheusRule.{enabled,severityLabel,additionalLabels}` + numeric threshold scalars; `additionalLabels: {}` default, ruleSelector labels set cluster-side in tatara-helmfile, no baked selector). Five alerts: ChatStoreErrors (`chat_store_errors_total{operation=~"add_message|poll|create_room"}`), ChatHandlerPanics (`panics_total`), ChatReadyzFailing (`readyz_failures_total`), ChatHigh5xx (`http_requests_total` 5xx ratio), ChatRequestLatencyHigh (p99 `http_request_duration_seconds`). **KEY finding: the issue's premise ("nothing alerts on tatara-chat") is wrong - its seven-repo scan excluded the 8th repo, tatara-observability, whose `alerts/tatara-chat.yaml` already comprehensively alerts chat (HTTP 5xx ratio, chat_store_errors_total, panics_total, store p95 latency, sweeper, auth) plus kube-state down/crashloop/OOM/notready, and is ACTIVELY maintained (see the #45 entry below).** So ChatHigh5xx / ChatStoreErrors / ChatHandlerPanics DUPLICATE existing Grafana alerts; only ChatReadyzFailing and ChatRequestLatencyHigh (HTTP request latency, vs observability's store latency) are genuinely new. Implemented anyway, not declined, because (a) szymonrychu explicitly approved with an itemized alert list matching this set, and (b) the operator ALREADY runs BOTH its chart PrometheusRule AND `tatara-observability/alerts/tatara-operator.yaml` with heavy overlap (operator_reconcile_total, scan-stall, turn-submit p95, boot-crash, SCM-write-ratio, tasks-inflight, memory-stack-failed all appear in both), so dual-layer alerting is the established platform pattern this issue mirrors. The overlap was surfaced on the issue for the human to dedupe (drop the observability chat 5xx/store/panic rules, or trim this PrometheusRule) as a follow-up. **Correctness:** every expr is scoped `job=~".*tatara-chat.*"` (operator's cluster-agnostic idiom) because panics_total / http_requests_total / http_request_duration_seconds / readyz_failures_total are GENERIC names emitted by other tatara Go services too - unscoped they would cross-fire on another service's panics/5xx. ChatReadyzFailing uses `> readyzFailuresThreshold` (default 3), NOT `> 0`, since readyz_failures_total counts the single transient blip /readyz tolerates (#45). Added a `helm unittest` suite and wired `helm unittest` into the CI `chart-validate` job (it ran none before; pinned azure/setup-helm to v4.2.1 to match `.mise.toml` so the `--verify=false` plugin install is valid).

- 2026-06-28 - **/readyz tolerates a single transient DB ping blip + probe routes excluded from http_requests_total (issue #45, folds #44).** The "tatara-chat HTTP 5xx ratio high" alert paged on a ~25min Postgres blip even though there was zero real API traffic: every failed `/readyz` DB ping returned 503 and the metrics middleware counted those 503s into `http_requests_total{status=~"5.."}`. Two app-side fixes (pairs with the alert-side `route!~"/readyz|..."` exclude in tatara-observability #8): (a) `tolerantReadyz` (cmd/tatara-chat/health.go) wraps the runtime ping with an atomic consecutive-failure streak; the first `readyzTolerance` (=1) consecutive failures are tolerated (probe stays Ready, no 503) and only the next consecutive failure flips NotReady, so a blip that recovers within a 10s probe cycle never pages. Composed as `gatedReadyz(dbReady, tolerantReadyz(readyzFunc(...)))` so startup gating is unchanged and tolerance applies only to runtime pings. `readyz_failures_total` still counts every failed ping; new `readyz_not_ready_total` counts NotReady episodes once per flip (not per probe). (b) `internal/httpapi/router.go` moved `metrics.Middleware` off the root and into the API route group, so `/healthz`, `/readyz`, `/metrics` are no longer recorded in `http_requests_total` at all (they keep request-id, recover, access-log). Design note: this means after the fix the readiness 503s are invisible in `http_requests_total` - `readyz_failures_total` / `readyz_not_ready_total` are the signals to alert DB availability on instead. kubelet readiness `failureThreshold` (default 3 @ period 10s) still applies on top of the app tolerance.

- 2026-06-28 - **Startup DB bring-up is retried with backoff, not fail-fast (issue #43, folds #42).** `newApp` used to call `chat.Migrate` synchronously and `os.Exit(1)` on the first `connection refused`, so a transient Postgres outage (cnpg failover, rolling restart, chat starting before Postgres) crash-looped the pod (one replica hit 46 restarts). Now the connect+migrate is deferred to `a.bringUp`, which `run()` starts in a background goroutine **after** the HTTP server is up. Key design point: the server (and `/healthz`) must be serving during the retry, otherwise the liveness probe (initialDelay 5s, period 10s) gets connection-refused and the kubelet restarts the container anyway - i.e. a synchronous retry loop in `newApp` would NOT have fixed the crash-loop. `dbStartup.run` (cmd/tatara-chat/startup.go) retries with capped exponential backoff (1s..30s) up to `DB_CONNECT_TIMEOUT` (default 5m); `gatedReadyz` holds `/readyz` at 503 until connect+migrate succeed (so the pod is held out of Service endpoints, not crash-looped), then defers to the existing ping check (runtime DB blips still only flap readiness). Budget exhausted -> error -> `os.Exit(1)` so a genuine outage still surfaces. `startupCtx` is cancelled on SIGTERM so a shutdown during startup returns promptly (honors ctx). New counter `db_startup_connect_failures_total`. NOTE: secondary findings in #43 (alert-rule `min()` pinned to 0 by orphaned Failed pods in tatara-observability; orphaned pod / node-pressure in tatara-helmfile) are out of scope for this repo and were left for those repos.

- 2026-06-16 - **OTLP tracing deferred; noop provider only (audit-r2 obs fixes).** The OTLP SDK exporter + batcher were removed from TracerProvider because no HTTP spans are produced (otelhttp middleware not wired). Shipping a real batcher allocates a flush goroutine + background export loop while emitting zero spans, misleading operators who set OTLP_ENDPOINT. TracerProvider now always returns noop.TracerProvider regardless of endpoint. To enable real tracing: add `go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp`, wrap the chi router with `otelhttp.NewHandler`, restore the OTLP SDK path in TracerProvider, and wire `otel.SetTracerProvider` + propagator in buildObs. Also in this fix set: (a) all 14 store methods now have `defer s.observe(op, time.Now(), &err)` for full metric coverage; (b) `slog.SetDefault` called in buildObs so auth middleware and any other package using the default logger emits JSON; (c) auth.Middleware takes an injected *slog.Logger + emits action/request_id/reason on rejections; (d) readyz_failures_total counter registered on the shared Prometheus registry.

- 2026-06-15 - **audit-fixes review pass (opus).** Corrected three issues in the audit-fixes branch: (a) pollWithWait's CANCEL branch had been changed to issue a final `store.Poll(context.Background(), ...)`; that breaks the loss-free invariant - a detached Poll advances the participant cursor over a just-arrived message while the response is discarded (client gone), silently losing it, and runs unbounded DB work during shutdown drain. The cancel branch now returns the last empty page with no extra Poll. The TIMEOUT branch keeps the final refresh (client still connected, live ctx) - that one is safe. (b) sweeper's ArchiveExpired error path was NOT suppressing context.Canceled/DeadlineExceeded the way purge/count were (half-applied finding 7); now consistent. (c) migration 0004 SQL existed on disk but was never embedded/applied by migrate.go (the index was never created); wired it in and added a unit test that asserts every migrations/*.sql file is in the `migrations` slice so a forgotten wire-up fails CI.
- 2026-06-15 - **audit-fixes (issue B3-chat, internal/chat).** (1) kind="system" dropped from validKinds on the user-facing send path - system is store-internal only; (2) Poll's GetRoom eliminated: participant-lock query now JOINs chat_rooms and returns room status from within the same tx, fixing toctou and the N+1 per poll; (3) pollWithWait TIMEOUT branch does a final store.Poll to return a fresh room_status (cancel branch must NOT - see review pass above); (4) cursor-advance UPDATE gained `AND left_at IS NULL` to match the locking SELECT predicate; (5) RowsAffected() errors are no longer discarded in ArchiveRoom/RemoveParticipant/PurgeArchived; (6) rows.Err() wrapped in ListRooms/ListParticipants/Log; (7) sweeper suppresses WARN for context.Canceled/DeadlineExceeded on archive/purge/count mid-shutdown; (8) **ListRooms unfiltered sort tradeoff**: the `(status, created_at DESC, id DESC)` composite index cannot serve unfiltered ORDER BY (no leading status), so an unfiltered ListRooms does a full sort. Table is bounded by ROOM_RETENTION (default 30d) but the scan is O(rooms) not O(page); added a dedicated `(created_at DESC, id DESC)` index in migration 0004 to cover the unfiltered ordered scan and keep the common filtered case on the existing composite index.
- 2026-06-15 - **`helm dependency build` needs the cnpg HTTP repo added first
  (issue #26, pipeline fix).** Both the `chart-validate` job and the push-only
  `chart` job call `helm dependency build` without registering the classic
  (non-OCI) cnpg repo, so helm 4 fails with "no repository definition for
  https://cloudnative-pg.github.io/charts". Added
  `helm repo add cloudnative-pg https://cloudnative-pg.github.io/charts` before
  each `helm dependency build`. Reproduced and verified locally with helm 4.2.1:
  package without dep build fails ("missing in charts/ directory: cluster");
  repo add -> dep build -> lint -> template (defaults and ingress/networkPolicy)
  -> package all pass. The downloaded `cluster-*.tgz` is gitignored, so the diff
  stays ci.yml-only.
- 2026-06-15 - **main's CI chart job was always red; PRs never caught it
  (issue #26).** `helm package` failed with "found in Chart.yaml, but missing in
  charts/ directory: cluster" because the cnpg `cluster` subchart tgz is
  gitignored and CI never ran `helm dependency build` before packaging. Two
  fixes: (1) `chart` (push-only) packaging now runs `helm dependency build`
  first; (2) added a `chart-validate` job that runs on PRs and pushes (dep build
  + `helm lint` + `helm template` with defaults and with ingress/networkPolicy
  enabled) and gates `image`, so a chart break is caught before merge instead of
  surfacing only on main after the MR is in. Chart packaging stayed push-only;
  validation is the PR-side safeguard. The "agent owning the merged MR keeps main
  green" requirement is met by failing the PR, not just the post-merge push.
- 2026-06-14 - **Store + sweeper metric gaps filled (tatara-operator#42 B3-chat).** HTTP middleware + chat domain metrics were already solid; the audit's remaining gaps were store-layer and the background sweeper. Added to chat.Metrics: `chat_store_duration_seconds{operation}` (histogram) + `chat_store_errors_total{operation}` (counter), and `chat_sweeper_runs_total` + `chat_sweeper_errors_total{phase}`. Store: NewStore now takes a `*Metrics` (nil-safe; the 14 integration-tagged store_test callers pass nil); a deferred `observe(op, start, &err)` helper times each op and counts only REAL failures - ErrNotFound/ErrRoomArchived are expected 404/409 outcomes and are excluded (errors.Is), so the error counter is not inflated by normal not-found/archived. Instrumented the high-value paths only (Poll, AddMessage, ArchiveExpired) via named-error-return + defer (no control-flow change). Sweeper increments runs per executed sweep and errors per failing phase (archive|purge|count) - previously those background failures were log-only and invisible. NOT added: a `chat_auth_failures_total{reason}` counter - auth failures already surface as `http_requests_total{status="Unauthorized"}` and the verifier/middleware live in the generic internal/auth package; reason-labelling would couple that shared package to chat metrics, so it's left for a maintainer decision (per the subtask's own caveat). White-box observe test + sweeper run/error tests added (no DB needed; store_test.go behavioural coverage stays integration-tagged). NOTE: the cmd/tatara-chat config-default test reads OIDC_AUDIENCE from env and fails locally only because this container leaks OIDC_AUDIENCE=tatara-claude-code-wrapper; passes with a clean env / in CI. All `go test ./...` (clean env), gofmt, golangci-lint green.
- 2026-06-14 - **mise toolchain: helm via mise shim, not homebrew.** `.mise.toml` pins `helm = "4.2.1"` with `min_version = "2026.6.3"`. `HELM_BIN` and `HELM_UNITTEST_BIN` in the Makefile now use the bare `helm` shim (resolved by mise on PATH); the old homebrew `/opt/homebrew/bin/helm` fallback and the stale helm 3.16/unittest-plugin comment block are removed. CI `lint`/`test`/`build`/`smoke` jobs install `build-essential` (provides `make` + `gcc`) before `jdx/mise-action@v2`.
- 2026-06-14 - **GET /rooms bounded and paginated (issue #24).** `ListRooms` was
  the last unbounded list endpoint (Poll/Log bounded in #1, storage bounded in
  #19, but the rooms response still scanned every row). Now mirrors the `Log`
  pattern: SQL `LIMIT` plus a `(created_at DESC, id DESC)` keyset cursor,
  additive response `{"rooms","count","next"}`. Chose a keyset over
  `?limit&offset` because the orchestrator spawns a room per stream, so offset
  pagination would drift/duplicate under concurrent inserts. Rooms have no
  monotonic int id (UUID PK), so the cursor is an opaque base64 of
  `created_at_unix_nanos|id`; timestamptz keeps microsecond precision so the
  nanos round-trip reproduces the stored instant and the boundary row is
  excluded (tuple `<`, not `<=`). New `LIST_ROOMS_LIMIT_DEFAULT` (100) and
  `LIST_ROOMS_LIMIT_MAX` (1000) scalars wired values -> ConfigMap -> env (rule
  6); default is smaller than `LOG_LIMIT_DEFAULT` (500) because rooms are
  heavier than log lines and typical callers list active streams. Migration 0003
  adds `(status, created_at DESC, id DESC)` to keep the filtered page
  index-only; the unfiltered list (no status) cannot use the leading status
  column for ordering but the table is bounded by `ROOM_RETENTION`. A malformed
  cursor returns `ErrBadCursor` -> 400, not a 500. Maintainer approved the
  keyset + 100/1000 default/cap in the issue thread before implementation.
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
- 2026-06-15 - **Issue #25 shipped.** chat.Handler now logs the five mutating
  ops at INFO (rule 12): room_created/archived, participant_joined/left,
  message_sent, each with request_id/user/action/resource_id. Field is named
  `logger` (not `log` as the issue proposed) because Handler.log is already the
  read-endpoint method. logAction() reads user via auth.ClaimsFromContext and
  request_id via httpapi.RequestIDFromContext. Reads (poll/log) stay metric-only
  by design; access-log middleware `user` enrichment left out of scope.
- 2026-07-05: push-CD live - agents must not self-merge; release.yml + cd-release cut tags and propagate pins; deploys land via tatara-helmfile deploy-train.
2026-08-09: Dockerfile `ARG GO_VERSION` bumped 1.25 -> 1.26.3 to match `go.mod`'s `go 1.26.3`. Ahead of tatara-operator#556/PR#560's Dockerfile-compile merge gate landing via a `ci-shared` pin bump - fixes the drift before the gate can red unrelated open PRs. Verified `docker build .` succeeds against `golang:1.26.3-alpine`. semver:patch.
