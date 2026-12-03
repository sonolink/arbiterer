-- +goose NO TRANSACTION

-- +goose Up
ALTER TABLE github_discord_connections
  ADD COLUMN IF NOT EXISTS linked_at TIMESTAMPTZ NOT NULL DEFAULT NOW();

ALTER TYPE setup_comment_status ADD VALUE IF NOT EXISTS 'expired';

-- +goose Down
ALTER TABLE github_discord_connections
  DROP COLUMN IF EXISTS linked_at;

-- Postgres cannot drop enum values; the extra value is harmless.
SELECT 1;
