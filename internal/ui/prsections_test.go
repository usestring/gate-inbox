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

func TestSectionItemsKeepCodeIndentation(t *testing.T) {
	items := sectionItems("- Run:\n  ```python\n  if ready:\n  \trun_test()\n  ```")
	want := []string{"• Run:", "```python", "if ready:", "    run_test()", "```"}
	if len(items) != len(want) {
		t.Fatalf("items = %#v, want %q", items, want)
	}
	for i := range want {
		if items[i].text != want[i] {
			t.Errorf("item %d = %q, want %q", i, items[i].text, want[i])
		}
	}
}
