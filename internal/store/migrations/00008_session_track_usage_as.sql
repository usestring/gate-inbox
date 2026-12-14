-- The workload a session's CLI Proxy usage is tracked under, as its launch
-- declared it (create_session track_usage_as, or the launch command's
-- --track-usage-as). An empty column is a session that is not tracked, which
-- every existing row is: tracking is an opt-in at launch, never backfilled.
--
-- A column with a constant default is safe beside an older build that still
-- has the database open: it reads and writes the rows as before and never
-- names the column, so a row it creates is simply untracked.

-- +goose Up
ALTER TABLE sessions ADD COLUMN track_usage_as TEXT NOT NULL DEFAULT '';

-- +goose Down
ALTER TABLE sessions DROP COLUMN track_usage_as;
