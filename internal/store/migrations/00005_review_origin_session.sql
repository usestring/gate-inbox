-- The session that opened a review ask's pull request, recorded when an
-- ingest first resolves it. Until now the origin was only joined at read time
-- from session_prs, which knows a pull request only if the board saw its
-- session paste the link. A pull request whose body names the session that
-- opened it, as a gi_<id> tmux session or the agent's own session id, now
-- finds it too, and once recorded the link outlasts the session_prs row. An
-- empty column is an origin not yet known.

-- +goose Up
ALTER TABLE review_requests ADD COLUMN origin_session_id TEXT NOT NULL DEFAULT '';

-- +goose Down
ALTER TABLE review_requests DROP COLUMN origin_session_id;
