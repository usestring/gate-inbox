package ui

import "testing"

func TestSectionItemsKeepCodeSpansLiteral(t *testing.T) {
	items := sectionItems("- [ ] Run `print(pkg.__version__)` and **check** it\n\n`2**10` is **1024**")
	want := []sectionItem{
		{text: "[ ] Run print(pkg.__version__) and check it", unchecked: true},
		{text: "2**10 is 1024"},
	}
	if len(items) != len(want) {
		t.Fatalf("items = %#v, want %#v", items, want)
	}
	for i := range want {
		if items[i] != want[i] {
			t.Errorf("item %d = %#v, want %#v", i, items[i], want[i])
		}
	}
}
