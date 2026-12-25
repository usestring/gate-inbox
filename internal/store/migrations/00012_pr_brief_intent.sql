-- Why a pull request exists, as its briefing session read it from the
-- description, linked issue and commits. The review page shows it first,
-- ahead of the description's own wording. An empty column is a brief written
-- before the field existed, and the page falls back to the description.
--
-- A column with a constant default is safe beside an older build that still
-- has the database open: it writes briefs without naming the column, so a
-- brief it rewrites keeps the intent the previous brief recorded.

-- +goose Up
ALTER TABLE pr_briefs ADD COLUMN intent TEXT NOT NULL DEFAULT '';

-- +goose Down
ALTER TABLE pr_briefs DROP COLUMN intent;
