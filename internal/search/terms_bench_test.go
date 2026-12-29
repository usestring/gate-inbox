package search

import "testing"

// BenchmarkSearchTerms is one- and several-word queries against the same
// 50-session index as BenchmarkSearch. "repeat" asks the same query again,
// as a re-render does, with the narrowing cache warm; "fresh" asks it after an
// unrelated query, as the first keystroke of a new word does. It uses Search
// alone so it runs unchanged against an older tree for comparison.
func BenchmarkSearchTerms(b *testing.B) {
	targets, _ := genCorpus(b, corpusShape{sessions: 50, bytesPer: 1 << 20, hugeEvery: 10})
	x := New(Options{})
	defer x.Close()
	coldIndex(b, x, targets, 8<<20)
	queries := []string{
		"collector",
		"xyzzy-absent",
		"collector rollout",
		"rollout collector",
		`"collector rollout"`,
		"collector ci",
		"terraform apply plan",
		"xyzzy-absent collector",
		"db-*-07 collector",
	}
	for _, query := range queries {
		b.Run("repeat/"+query, func(b *testing.B) {
			for i := 0; i < b.N; i++ {
				if _, _, err := x.Search(query, 200); err != nil {
					b.Fatal(err)
				}
			}
		})
		b.Run("fresh/"+query, func(b *testing.B) {
			for i := 0; i < b.N; i++ {
				b.StopTimer()
				if _, _, err := x.Search("unrelated-reset-query", 200); err != nil {
					b.Fatal(err)
				}
				b.StartTimer()
				if _, _, err := x.Search(query, 200); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
