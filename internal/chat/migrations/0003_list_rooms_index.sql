-- Support the GET /rooms keyset page: ListRooms filters by status and pages on
-- a (created_at DESC, id DESC) keyset. This index keeps the filtered page
-- index-only. The unfiltered list (no status) cannot use the leading status
-- column for ordering, but the table is bounded by ROOM_RETENTION so the scan
-- stays small.
CREATE INDEX IF NOT EXISTS idx_chat_rooms_status_created
    ON chat_rooms (status, created_at DESC, id DESC);
