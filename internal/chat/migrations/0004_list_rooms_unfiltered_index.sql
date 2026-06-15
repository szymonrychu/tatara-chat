-- Cover the unfiltered ListRooms ORDER BY (created_at DESC, id DESC) with a
-- dedicated index so Postgres does not fall back to a full sort.
-- The composite idx_chat_rooms_status_created cannot serve this ORDER BY because
-- its leading status column is not present in the predicate-less query.
CREATE INDEX IF NOT EXISTS idx_chat_rooms_created
    ON chat_rooms (created_at DESC, id DESC);
