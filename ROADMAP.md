# ROADMAP.md - tatara-chat

Statuses: planned, in progress, shipped.

---

## v0.1.0 - MVP

**Status:** in progress

REST rooms/participants/messages, cursor polling, 24h TTL sweeper, OIDC
audience `tatara-chat`, cnpg-backed, cluster-agnostic chart.

## Follow-on (separate plans)

- NetworkPolicy template (MVP deferred; add once deployed and baseline traffic known).
- tatara-cli `chat` MCP tool group + REST client.
- Keycloak `tatara-chat` confidential client + audience mapper entry.
- infra/helmfile `tatara` bucket release + ingress + live smoke.
