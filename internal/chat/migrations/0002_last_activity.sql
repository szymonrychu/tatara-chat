-- Track per-room last activity so the TTL sweep archives on idle, not on age
-- from creation. Backfill from existing message timestamps; an empty room
-- falls back to created_at.
ALTER TABLE chat_rooms ADD COLUMN IF NOT EXISTS last_activity_at TIMESTAMPTZ;

UPDATE chat_rooms r
SET last_activity_at = GREATEST(
        r.created_at,
        COALESCE((SELECT MAX(m.created_at) FROM chat_messages m WHERE m.room_id = r.id), r.created_at)
    )
WHERE r.last_activity_at IS NULL;

ALTER TABLE chat_rooms ALTER COLUMN last_activity_at SET DEFAULT NOW();

DO $$
BEGIN
    IF EXISTS (
        SELECT 1 FROM information_schema.columns
        WHERE table_name = 'chat_rooms'
          AND column_name = 'last_activity_at'
          AND is_nullable = 'YES'
    ) THEN
        ALTER TABLE chat_rooms ALTER COLUMN last_activity_at SET NOT NULL;
    END IF;
END
$$;

CREATE INDEX IF NOT EXISTS idx_chat_rooms_activity ON chat_rooms (status, last_activity_at);
