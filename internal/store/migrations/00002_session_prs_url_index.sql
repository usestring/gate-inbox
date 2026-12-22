-- OpenReviewRequests finds the session that opened each pull request in the
-- queue by its URL. session_prs is keyed by session first, so without this
-- index every ask scanned the whole table.

-- +goose Up
CREATE INDEX IF NOT EXISTS session_prs_url ON session_prs (url);

-- +goose Down
DROP INDEX IF EXISTS session_prs_url;
