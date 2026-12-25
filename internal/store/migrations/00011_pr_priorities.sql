-- The tier the operator gave one pull request in the review queue. Until now a
-- review could only queue at the tier of the session that opened it or of its
-- review chat, so a pull request with neither could not be tiered at all. Once
-- set, this tier is the review's, lower or higher than the inherited one.
-- internal/store/prpriorities.go says more.

-- +goose Up
CREATE TABLE pr_priorities (
	repo   TEXT    NOT NULL,
	number INTEGER NOT NULL,
	tier   TEXT    NOT NULL,
	PRIMARY KEY (repo, number)
) WITHOUT ROWID;

-- +goose Down
DROP TABLE pr_priorities;
