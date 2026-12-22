package convo

import (
	"bytes"
	"encoding/json"
	"os"

	"github.com/google/uuid"
)

// continuedTailBytes is how much of a transcript's end is searched for its
// continued-in records. Claude Code appends one when the conversation moves
// on and looks for it near the file's end itself, so the window only has to
// reach past what the old process may still append after it.
const continuedTailBytes = 1 << 20

// maxContinuationReads bounds how many transcripts Continues reads. Each link
// is one time the session was carried into a new id, so a real chain is a
// handful long; the bound is against a loop.
const maxContinuationReads = 16

// continuedIn is every conversation the transcript at path says it continued
// in, oldest first. Claude Code writes a continued-in record into a
// conversation's transcript when it carries the conversation on under a new
// id in another process, which is what backgrounding a session does. An id
// that is not a canonical UUID is dropped, since it becomes a file name.
func continuedIn(path string) []string {
	info, err := os.Stat(path)
	if err != nil {
		return nil
	}
	raw, err := readTail(path, info.Size(), continuedTailBytes)
	if err != nil {
		return nil
	}
	var out []string
	for _, line := range bytes.Split(raw, []byte{'\n'}) {
		if !bytes.Contains(line, []byte(`"continued-in"`)) {
			continue
		}
		var rec struct {
			Type                 string `json:"type"`
			ContinuedInSessionID string `json:"continuedInSessionId"`
		}
		if json.Unmarshal(line, &rec) != nil || rec.Type != "continued-in" {
			continue
		}
		if parsed, err := uuid.Parse(rec.ContinuedInSessionID); err != nil || parsed.String() != rec.ContinuedInSessionID {
			continue
		}
		out = append(out, rec.ContinuedInSessionID)
	}
	return out
}

// Continues reports whether Claude Code's own records carry conversation from
// on into to: from's transcript says it continued in to, or in a conversation
// whose transcript does, and so on. cwd is where to look for the transcripts
// first, as for TranscriptFor.
func Continues(claudeHome, from, to, cwd string) bool {
	if from == "" || to == "" || from == to {
		return false
	}
	seen := map[string]bool{from: true}
	queue := []string{from}
	for reads := 0; len(queue) > 0 && reads < maxContinuationReads; reads++ {
		next := continuedIn(TranscriptFor(claudeHome, queue[0], cwd))
		queue = queue[1:]
		for _, id := range next {
			if id == to {
				return true
			}
			if !seen[id] {
				seen[id] = true
				queue = append(queue, id)
			}
		}
	}
	return false
}
