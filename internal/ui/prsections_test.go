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

func TestSectionRowsKeepAnUncheckedTasksCodePastTheCap(t *testing.T) {
	text := "- [x] one\n- [x] two\n- [x] three\n- [x] four\n- [x] five\n- [x] six\n" +
		"- [ ] On staging:\n\n  ```sh\n  make smoke\n  ```\n\n```sh\ndone-only\n```"
	rows, cut := sectionRows("Test plan", text, 80, 5)
	if !cut {
		t.Fatal("cut = false, want the sixth done task cut")
	}
	var got []string
	for _, row := range rows {
		got = append(got, row[1].Text)
	}
	want := []string{"✓ one", "✓ two", "✓ three", "✓ four", "✓ five…", "[ ] On staging:", "```sh", "make smoke", "```…"}
	if len(got) != len(want) {
		t.Fatalf("rows = %q, want %q", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("row %d = %q, want %q", i, got[i], want[i])
		}
	}
}
