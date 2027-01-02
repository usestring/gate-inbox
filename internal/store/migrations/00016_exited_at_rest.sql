-- Whether a session's agent was at rest when its pane went. The status write
-- that sets a row dead replaces the status it read, and last_status_at with
-- it, so afterwards nothing says whether the agent had finished its turn or
-- was cut off in the middle of one by a reboot, a crash or a lost tmux server.
-- The child sweep needs that to tell a final report from an interim one.
--
-- The column holds the launch (agent_launched_at, or created_at for a session
-- never relaunched) of the agent that was idle or finished when the row was
-- written dead, and 0 otherwise. A relaunch moves the launch, so a value from
-- an earlier life never matches the agent now in the row, and nothing has to
-- clear it: an older build that writes a row dead without naming this column
-- leaves a value that does not match, which reads as "not known to have been
-- at rest". internal/store/exitedatrest.go says how it is written and
-- AutoArchivableChildren in store.go how it is read.
--
-- A column with a constant default is safe beside an older build that still
-- has the database open: it never names the column.

-- +goose Up
ALTER TABLE sessions ADD COLUMN exited_at_rest INTEGER NOT NULL DEFAULT 0;

-- +goose Down
ALTER TABLE sessions DROP COLUMN exited_at_rest;
