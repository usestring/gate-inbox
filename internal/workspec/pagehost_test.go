package workspec

import (
	"reflect"
	"testing"
)

// The pre-check is literal text every match contains and a transcript writes unescaped, so a line
// without it can be skipped undecoded.
func TestPageHostMarksAreTextEveryMatchHas(t *testing.T) {
	for _, tc := range []struct{ expr, want string }{
		{`artifactserver (artifacts )?publish`, "artifactserver "},
		{`(?:pagectl|pc) publish\b`, " publish"},
		{`https://pages\.example\.com/review\?artifact=(?P<id>[^&\s"]+)`, "https://pages.example.com/review?artifact="},
		{`"name":\s*"x-long-literal"`, "x-long-literal"},
		{`(?i)PageCtl publish`, ""},
	} {
		parsed, err := NewPageHost("h", tc.expr, `https://x\.example\.com/`, "", "")
		if tc.want == "" {
			if err == nil {
				t.Errorf("%s: accepted with no case-sensitive text", tc.expr)
			}
			continue
		}
		if err != nil {
			t.Fatalf("%s: %v", tc.expr, err)
		}
		if got := string(parsed.PublishMark); got != tc.want {
			t.Errorf("%s: pre-check %q, want %q", tc.expr, got, tc.want)
		}
	}
}

// A result's addresses are the host's pages, one per id with the last address printed for it.
// The title comes from the result when the host captures one, else from the address.
func TestPageHostPagesFromAPublishResult(t *testing.T) {
	withID, err := NewPageHost("pages", `pagectl publish`, `https://pages\.example\.com/review\?artifact=(?P<id>[A-Za-z0-9_]+)[^\s"]*`, `"name":\s*"([^"]+)"`, "")
	if err != nil {
		t.Fatal(err)
	}
	result := `{"artifact":{"id":"art_1","name":"Fleet audit"},"links":{"artifact":"https://pages.example.com/artifacts/art_1","review":"https://pages.example.com/review?artifact=art_1&version=ver_2","version":"https://tok.content.example.com/"}}`
	want := []HostPage{{Key: "host:pages:art_1", URL: "https://pages.example.com/review?artifact=art_1&version=ver_2", Title: "Fleet audit"}}
	if got := withID.Pages(result); !reflect.DeepEqual(got, want) {
		t.Errorf("pages = %+v, want %+v", got, want)
	}

	plain, err := NewPageHost("pages", `pagectl publish`, `https://pages\.example\.com/p/[A-Za-z0-9_/-]+`, "", "")
	if err != nil {
		t.Fatal(err)
	}
	got := plain.Pages("published https://pages.example.com/p/team/weekly-report/ and https://pages.example.com/p/team/weekly-report/")
	want = []HostPage{{Key: "https://pages.example.com/p/team/weekly-report/", URL: "https://pages.example.com/p/team/weekly-report/", Title: "weekly-report"}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("pages = %+v, want %+v", got, want)
	}
}

// A host whose page link is a per-version content address takes the page's identity from elsewhere
// in the result, so every version is the one page. A result the id pattern does not match is keyed
// by the address.
func TestPageHostIdentityFromTheResult(t *testing.T) {
	host, err := NewPageHost("pages", `pagectl publish`, `https://[a-z0-9-]+\.content\.example\.com/`,
		`"name":\s*"([^"]+)"`, `/review\?artifact=([A-Za-z0-9_]+)`)
	if err != nil {
		t.Fatal(err)
	}
	result := `{"artifact":{"id":"art_1","name":"Fleet audit"},"links":{"review":"https://pages.example.com/review?artifact=art_1&version=ver_2","version":"https://tok2.content.example.com/"}}`
	want := []HostPage{{Key: "host:pages:art_1", URL: "https://tok2.content.example.com/", Title: "Fleet audit"}}
	if got := host.Pages(result); !reflect.DeepEqual(got, want) {
		t.Errorf("pages = %+v, want %+v", got, want)
	}
	want = []HostPage{{Key: "https://tok3.content.example.com/", URL: "https://tok3.content.example.com/", Title: "tok3.content.example.com"}}
	if got := host.Pages(`published https://tok3.content.example.com/`); !reflect.DeepEqual(got, want) {
		t.Errorf("unmatched id: pages = %+v, want %+v", got, want)
	}
}
