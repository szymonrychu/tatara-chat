-- chat_handoffs stores one compact continuation summary per handoff_key (the
-- wrapper's stable-per-issue CONVERSATION_OBJECT_KEY). "Open" is existence:
-- there is no status column, and no history - an upsert overwrites the prior
-- summary for the same key (latest wins), and refine deletes stale/done rows.
CREATE TABLE IF NOT EXISTS chat_handoffs (
    id          UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    handoff_key TEXT NOT NULL UNIQUE,
    project     TEXT NOT NULL,
    repo        TEXT,
    kind        TEXT,
    created_by  TEXT NOT NULL,
    body        TEXT NOT NULL,
    created_at  TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at  TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
CREATE INDEX IF NOT EXISTS chat_handoffs_project_idx ON chat_handoffs (project, repo, updated_at DESC);
