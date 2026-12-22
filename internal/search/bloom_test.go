package search

import (
	"bytes"
	"math/bits"
	"math/rand/v2"
	"slices"
	"testing"
)

// Folding ORs each pair of neighbouring bits into one: every bit the full
// filter had is still there at half its index, and no other bit is.
func TestFoldPairsNeighbouringBits(t *testing.T) {
	rng := rand.New(rand.NewPCG(7, 11))
	for range 200 {
		full := make([]uint64, 8)
		for i := range full {
			// Sparse and dense words both, so pairs with one bit and with two.
			full[i] = rng.Uint64() & rng.Uint64() & rng.Uint64()
			if rng.IntN(3) == 0 {
				full[i] = rng.Uint64()
			}
		}
		half := append([]uint64(nil), full...)
		wantOnes := foldedOnes(half)
		fold(half)
		half = half[:len(full)/2]
		ones := 0
		for i := range len(full) * 64 {
			had := full[i/64]&(1<<(i%64)) != 0
			j := i / 2
			got := half[j/64]&(1<<(j%64)) != 0
			if had && !got {
				t.Fatalf("bit %d was set; its folded bit %d is not", i, j)
			}
			if i%2 == 0 {
				pair := had || full[(i+1)/64]&(1<<((i+1)%64)) != 0
				if got != pair {
					t.Fatalf("folded bit %d is %v; its pair %d,%d says %v", j, got, i, i+1, pair)
				}
			}
		}
		for _, w := range half {
			ones += bits.OnesCount64(w)
		}
		if ones != wantOnes {
			t.Fatalf("foldedOnes said %d bits; the fold set %d", wantOnes, ones)
		}
	}
}

// A build may start hashing at any size: the filter it keeps is the full-size
// one folded as far as foldable allows, whichever size it tried first.
func TestFilterDoesNotDependOnTheSizeTriedFirst(t *testing.T) {
	rng := rand.New(rand.NewPCG(19, 23))
	var scratch [bloomBits / 64]uint64
	var vocab []string
	for range 4000 {
		vocab = append(vocab, string(letters(rng, 3+rng.IntN(9), 'a')))
	}
	for _, n := range []int{0, 1, 3, 40, 900, 20000, blockBytes + bloomTail + 2} {
		for _, kinds := range []int{1, 30, len(vocab)} {
			s := &session{}
			for len(s.text) < n {
				s.text = append(s.text, vocab[rng.IntN(kinds)]...)
				s.text = append(s.text, ' ')
			}
			s.text = s.text[:n]
			start, end := s.trigramRange(0)
			want := foldedFromFull(s, start, end)
			for words := 1; words <= bloomBits/64; words *= 2 {
				got := s.buildBloom(start, end, words, &scratch)
				if got.shift != want.shift || got.ones != want.ones || !slices.Equal(got.words, want.words) {
					t.Fatalf("%d bytes of %d words, first tried at %d words: got %d words at shift %d with %d set, want %d at %d with %d",
						n, kinds, words, len(got.words), got.shift, got.ones, len(want.words), want.shift, want.ones)
				}
			}
		}
	}
}

// foldedFromFull is the definition buildBloom shortcuts: every trigram set at
// the full size, then folded while foldable allows the half.
func foldedFromFull(s *session, start, end int) bloom {
	f := bloom{words: make([]uint64, bloomBits/64)}
	for p := start; p < end; p++ {
		f.set(trigramBit(s.text[p], s.text[p+1], s.text[p+2]))
	}
	for len(f.words) > 1 {
		half := bloom{words: make([]uint64, len(f.words)/2), shift: f.shift + 1}
		for i, w := range f.words {
			for w != 0 {
				half.set(uint32(i*64+bits.TrailingZeros64(w)) << f.shift)
				w &= w - 1
			}
		}
		if !foldable(half.ones, len(half.words)*64) {
			break
		}
		f = half
	}
	return f
}

// A filter that misses a trigram hides a real hit, so no fold, append or
// rebuild may lose one. Appends of random sizes over a vocabulary that keeps
// growing run through new blocks, the tail a block reads past its end, folds,
// and the rebuild of a filter that appends filled past overfull; after each,
// every trigram of every block must be in its filter.
func TestFiltersHoldEveryTrigramThroughAppendsAndFolds(t *testing.T) {
	rng := rand.New(rand.NewPCG(3, 5))
	var scratch [bloomBits / 64]uint64
	s := &session{}
	var vocab []string
	word := func() string { return string(letters(rng, 3+rng.IntN(9), 'a')) }
	grew := 0
	add := func(text []byte) {
		was, sizes := len(s.text), filterSizes(s)
		s.text = append(s.text, text...)
		s.addTrigrams(was, &scratch)
		for b, size := range sizes {
			if len(s.blooms[b].words) > size {
				grew++
			}
		}
		checkFilters(t, s)
	}
	for len(s.text) < 3*blockBytes+blockBytes/2 {
		for range 1 + rng.IntN(20) {
			vocab = append(vocab, word())
		}
		// Near a block boundary, stop an append just past it, so the next
		// one starts inside the tail the previous block reads and its first
		// trigrams belong to two filters.
		if next := (len(s.text)/blockBytes + 1) * blockBytes; next-len(s.text) < 1<<14 {
			add(letters(rng, next+rng.IntN(bloomTail+2)-len(s.text), 'a'))
		}
		var text []byte
		for range 1 + rng.IntN(1500) {
			text = append(text, vocab[rng.IntN(len(vocab))]...)
			text = append(text, " \n"[rng.IntN(2)])
		}
		add(text)
	}
	if grew == 0 {
		t.Fatal("no append filled a folded filter past overfull, so the rebuild went untested")
	}
	if s.blooms[0].shift == 0 {
		t.Fatalf("a block of %d words left its filter full size", len(vocab))
	}

	// A trim rebuilds every filter from the text that is left.
	s.text = append([]byte(nil), s.text[blockBytes+12345:]...)
	s.rebuildBlooms(&scratch)
	if want := (len(s.text) + blockBytes - 1) / blockBytes; len(s.blooms) != want {
		t.Fatalf("rebuilt %d filters over %d bytes, want %d", len(s.blooms), len(s.text), want)
	}
	checkFilters(t, s)
}

// An append that starts anywhere in the tail a block reads past its end puts
// its first trigrams in that block's filter as well as its own. The block
// before it is one repeated byte, so its filter folds to a single word with
// a bit or two set, and a trigram the append failed to add is very unlikely
// to be hidden by one that is there.
func TestAppendsInABlocksTailReachItsFilter(t *testing.T) {
	rng := rand.New(rand.NewPCG(13, 17))
	var scratch [bloomBits / 64]uint64
	for at := blockBytes - 3; at <= blockBytes+bloomTail+3; at++ {
		s := &session{text: bytes.Repeat([]byte("a"), at)}
		s.addTrigrams(0, &scratch)
		s.text = append(s.text, letters(rng, 100, 'A')...)
		s.addTrigrams(at, &scratch)
		checkFilters(t, s)
	}
}

func letters(rng *rand.Rand, n int, first byte) []byte {
	b := make([]byte, n)
	for i := range b {
		b[i] = first + byte(rng.IntN(26))
	}
	return b
}

func filterSizes(s *session) []int {
	sizes := make([]int, len(s.blooms))
	for i, f := range s.blooms {
		sizes[i] = len(f.words)
	}
	return sizes
}

func checkFilters(t *testing.T, s *session) {
	t.Helper()
	for b := range s.blooms {
		f := &s.blooms[b]
		if len(f.words)<<f.shift != bloomBits/64 {
			t.Fatalf("block %d: %d words at shift %d do not cover the full filter", b, len(f.words), f.shift)
		}
		ones := 0
		for _, w := range f.words {
			ones += bits.OnesCount64(w)
		}
		if ones != f.ones {
			t.Fatalf("block %d counts %d bits set; %d are", b, f.ones, ones)
		}
		if f.shift > 0 && overfull(f.ones, len(f.words)*64) {
			t.Fatalf("block %d is %d/%d full and was not rebuilt", b, f.ones, len(f.words)*64)
		}
		// The range is spelled out rather than taken from trigramRange, so a
		// mistake there is caught too.
		start, end := b*blockBytes, min((b+1)*blockBytes+bloomTail, len(s.text)-2)
		for p := start; p < end; p++ {
			if !f.has(trigramBit(s.text[p], s.text[p+1], s.text[p+2])) {
				t.Fatalf("block %d (%d words) lost the trigram %q at %d", b, len(f.words), s.text[p:p+3], p)
			}
		}
	}
}
