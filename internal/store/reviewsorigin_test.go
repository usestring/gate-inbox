package store

import (
	"database/sql"
	"fmt"
	"reflect"
	"strconv"
	"testing"
	"time"
)

// OpenReviewRequests reads the origin sessions in one query and finds each
// pull request's sessions through the session_prs URL index. It must answer
// exactly as the query per origin session did: the same asks in the same
// order, each with the same origin.
func TestOpenReviewRequestsMatchesTheLookupPerOrigin(t *testing.T) {
	st := newTestStore(t)
	now := time.Unix(1700000000, 0)
	url := func(repo string, number int) string {
		return fmt.Sprintf("https://github.com/%s/pull/%d", repo, number)
	}
	// Several sessions per pull request, live and archived, two of them
	// created in the same minute so the id breaks the tie.
	for _, s := range []struct {
		id       string
		minute   int
		archived bool
		urls     []string
	}{
		{"a", 0, false, []string{url("o/r", 1), url("o/r", 5)}},
		{"b", 1, false, []string{url("o/r", 1), url("o/s", 4)}},
		{"c", 2, true, []string{url("o/r", 1), url("o/r", 2)}},
		{"d", 3, true, []string{url("o/r", 2)}},
		{"e", 1, false, []string{url("o/s", 4)}},
		{"f", 5, true, []string{url("o/s", 4), url("o/r", 5)}},
	} {
		sess := sample(s.id, "g")
		sess.CreatedAt = now.Add(time.Duration(s.minute) * time.Minute)
		if err := st.CreateSession(sess); err != nil {
			t.Fatal(err)
		}
		if err := st.RecordOpenedPRs(s.id, s.urls, now); err != nil {
			t.Fatal(err)
		}
		if s.archived {
			if err := st.SetArchived(s.id, true); err != nil {
				t.Fatal(err)
			}
		}
	}
	ask := func(repo string, number int, trigger, id string, minute int, draft bool) ReviewRequest {
		return ReviewRequest{Repo: repo, Number: number, Trigger: trigger, TriggerID: id,
			URL: url(repo, number), Draft: draft, TriggeredAt: now.Add(time.Duration(minute) * time.Minute)}
	}
	if _, err := st.UpsertReviewRequests([]ReviewRequest{
		ask("o/r", 1, "requested", "R_1", 3, false),
		ask("o/r", 1, "comment", "C_1", 1, false),
		ask("o/r", 2, "session", "pr:o/r#2", 2, false),
		ask("o/s", 4, "requested", "R_4", 2, false),
		ask("o/r", 3, "requested", "R_3", 2, false),
		ask("o/r", 5, "session", "pr:o/r#5", 4, true),
		ask("o/r", 5, "requested", "R_5", 4, true),
		ask("o/r", 7, "requested", "R_7", 0, false),
	}, now); err != nil {
		t.Fatal(err)
	}
	if err := st.SetPullRequestReviewState("o/r", 7, ReviewDismissed, "", "", now); err != nil {
		t.Fatal(err)
	}

	got, err := st.OpenReviewRequests()
	if err != nil {
		t.Fatal(err)
	}
	want, err := openReviewRequestsPerOrigin(st)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("OpenReviewRequests = %+v\nthe lookup per origin = %+v", got, want)
	}

	// The fixture reaches every case: a live session over an archived one,
	// the newest archived one when none is live, a tie, no session at all.
	var origins []string
	for _, r := range got {
		origins = append(origins, r.Repo+"#"+strconv.Itoa(r.Number)+" "+r.TriggerID+" "+r.OriginSessionID)
		if (r.OriginSession == nil) != (r.OriginSessionID == "") {
			t.Errorf("%s#%d: origin session %+v for id %q", r.Repo, r.Number, r.OriginSession, r.OriginSessionID)
		}
	}
	wantOrigins := []string{"o/r#1 C_1 b", "o/r#2 pr:o/r#2 d", "o/r#3 R_3 ", "o/s#4 R_4 b", "o/r#1 R_1 b", "o/r#5 R_5 a"}
	if !reflect.DeepEqual(origins, wantOrigins) {
		t.Fatalf("asks and origins = %q, want %q", origins, wantOrigins)
	}
}

// openReviewRequestsPerOrigin is OpenReviewRequests as it stood before it
// read the origin sessions in one query: the same select, then one Get per
// origin.
func openReviewRequestsPerOrigin(s *Store) ([]ReviewRequest, error) {
	rows, err := s.db.Query(`SELECT repo, number, trigger, trigger_id, title, author, url,
		head_sha, draft, additions, deletions, changed, checks, triggered_at, state, session_id,
		session_head, created_at, updated_at, difficulty, base_ref, conflicting,
		COALESCE((SELECT p.session_id FROM session_prs p JOIN sessions s ON s.id = p.session_id
			WHERE p.url = review_requests.url
			ORDER BY s.archived, s.created_at DESC, s.id LIMIT 1), '')
		FROM review_requests WHERE state IN (?, ?) AND NOT (trigger = 'session' AND draft)
		ORDER BY triggered_at, repo, number`, ReviewPending, ReviewStarted)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ReviewRequest
	for rows.Next() {
		var r ReviewRequest
		var triggered, created, updated int64
		if err := rows.Scan(&r.Repo, &r.Number, &r.Trigger, &r.TriggerID, &r.Title, &r.Author,
			&r.URL, &r.HeadSHA, &r.Draft, &r.Additions, &r.Deletions, &r.ChangedFiles, &r.Checks,
			&triggered, &r.State, &r.SessionID, &r.SessionHead, &created, &updated, &r.Difficulty,
			&r.BaseRef, &r.Conflicting, &r.OriginSessionID); err != nil {
			return nil, err
		}
		r.TriggeredAt = decodeTime(triggered)
		r.CreatedAt, r.UpdatedAt = time.UnixMilli(created), time.UnixMilli(updated)
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	origins := map[string]*Session{}
	for i := range out {
		id := out[i].OriginSessionID
		if id == "" {
			continue
		}
		if origins[id] == nil {
			origin, err := s.Get(id)
			if err == sql.ErrNoRows {
				continue
			}
			if err != nil {
				return nil, err
			}
			origins[id] = &origin
		}
		out[i].OriginSession = origins[id]
	}
	return out, nil
}
