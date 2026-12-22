package band

import "testing"

func TestHas(t *testing.T) {
	cases := []struct {
		text string
		want bool
	}{
		{"[gate-inbox] From agent \"x\"", true},
		{"[gate-inbox]", true},
		{"fix the [gate-inbox] build", false},
		{" [gate-inbox] leading space", false},
		{"[gate inbox] near miss", false},
		{"[gate-inbox 2/3] m4 from \"x\" (aaaa0001) 10:00.", true},
		{"[gate-inbox 2/] near miss", false},
		{"", false},
	}
	for _, tc := range cases {
		if got := Has(tc.text); got != tc.want {
			t.Errorf("Has(%q) = %v, want %v", tc.text, got, tc.want)
		}
	}
}

func TestNumbered(t *testing.T) {
	if got := Numbered(1, 2); got != "[gate-inbox 1/2]" || !Has(got) {
		t.Fatalf("Numbered(1, 2) = %q", got)
	}
}

func TestWrapped(t *testing.T) {
	cases := []struct {
		text string
		want bool
	}{
		{"[gate-inbox] m1 from \"p\" (p1) 21:28.\n<gi-SWTWVZCK>\nhi\n</gi-SWTWVZCK>", true},
		{"[gate-inbox] Notice, 21:28.\n<gi-notice-SWTWVZCK>\nhi\n</gi-notice-SWTWVZCK>", true},
		{"[gate-inbox] Extension \"x\", 21:28.\n<gi-ext-SWTWVZCK>\nhi\n</gi-ext-SWTWVZCK>", true},
		{"----GATE-INBOX-NOTICE-AB12CD34----\nhi\n----GATE-INBOX-NOTICE-AB12CD34----", true},
		{"----EXTENSION-MESSAGE-AB12CD34----\nhi", true},
		{"----CROSS-SESSION-MESSAGE-p1-AB12CD34----\nhi", true},
		{"fix the <gi-other-SWTWVZCK> parser", false},
		{"<gi-swtwvzck>", false},
		{"fix the login bug", false},
	}
	for _, tc := range cases {
		if got := Wrapped(tc.text); got != tc.want {
			t.Errorf("Wrapped(%q) = %v, want %v", tc.text, got, tc.want)
		}
	}
}
