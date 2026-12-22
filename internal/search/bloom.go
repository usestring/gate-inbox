package search

// A session's text is scanned in blocks, and each block carries a bloom
// filter of the trigrams that start inside it. A query's own trigrams are
// looked up before the block is read, so a term that is not there costs a
// few dozen bit tests per block rather than a sweep of its bytes; only the
// blocks that may hold the term are scanned, and a false positive costs one
// scan, never a wrong answer.
//
// Sizing: a 256KB block holds up to 256K distinct trigram positions; 512K
// bits with one hash fill to about 40%, so a nine-character query (seven
// trigrams) falsely passes 0.4^7 of the blocks — a fraction of a percent.
// That is the worst case, and real transcripts are nowhere near it: they
// repeat the same words, paths and identifiers, and a full block of them
// fills its 512K bits to a few percent. So each filter is the full-size one
// folded in half for as long as the half stays at most an eighth full. On
// the operator's transcripts that is a quarter of the memory of full-size
// filters, for a query scanning a few percent more blocks. Most of the blocks
// a query scans for nothing hold every one of its trigrams, just not in a
// row, so filling each filter to a quarter instead saves another half of the
// memory but adds a fifth to that scanning.

import "math/bits"

const (
	// blockBytes is the text one filter covers, and the unit of scan work.
	blockBytes = 256 << 10
	// bloomTail is how far past its block a filter keeps reading, so a term
	// that starts inside the block and runs into the next is still found
	// through the block's own filter. A query longer than this is tested by
	// its first bloomTail bytes alone.
	bloomTail = 64
	// bloomLog is the full filter's size as a power of two, and trigramBit's
	// width: a folded filter of 2^k bits keeps the top k of a trigram's bits.
	bloomLog  = 19
	bloomBits = 1 << bloomLog
	// newlineStep is the spacing of the running turn count a hit's recency
	// is read from.
	newlineStep = 1 << 10
)

// bloom is one block's filter. It holds 2^(bloomLog-shift) bits, at least a
// word's worth, and a trigram's bit is trigramBit shifted down by shift:
// folding halves the filter by OR-ing each pair of neighbouring bits into
// one, so a term the full filter held is still held at every fold.
type bloom struct {
	words []uint64
	shift uint8
	// ones is how many bits are set, which is how an append that keeps
	// adding to a folded filter knows it has made it overfull.
	ones int
}

// A filter folds while the half would be at most an eighth full; one that
// appends fill past three sixteenths is rebuilt from its block's text and
// folded again, which leaves room for the next appends before the next
// rebuild.
func foldable(ones, size int) bool { return 8*ones <= size }
func overfull(ones, size int) bool { return 16*ones > 3*size }

// trigramBit hashes three bytes to a bit of a full-size filter.
func trigramBit(a, b, c byte) uint32 {
	h := (uint32(a)<<16 | uint32(b)<<8 | uint32(c)) * 0x9E3779B1
	return h >> (32 - bloomLog)
}

func (f *bloom) set(bit uint32) {
	bit >>= f.shift
	if w, m := &f.words[bit/64], uint64(1)<<(bit%64); *w&m == 0 {
		*w |= m
		f.ones++
	}
}

func (f *bloom) has(bit uint32) bool {
	bit >>= f.shift
	return f.words[bit/64]&(1<<(bit%64)) != 0
}

// mayHold is false only when the block certainly lacks the needle. A needle
// too short for a trigram cannot be filtered and passes.
func (f *bloom) mayHold(n needle) bool {
	for _, bit := range n.bits {
		if !f.has(bit) {
			return false
		}
	}
	return true
}

// mayHoldAll is the session-level test for a wildcard query: every segment
// must be possible in some block.
func (s *session) mayHoldAll(parts []needle) bool {
	for _, part := range parts {
		found := len(part.bits) == 0
		for i := range s.blooms {
			if s.blooms[i].mayHold(part) {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	return true
}

// addTrigrams folds the trigrams starting at or after byte offset from into
// the filters. A trigram lands in its own block's filter and, when it starts
// within bloomTail of a block boundary, in the previous block's too. A block
// new to this append gets a filter built for it; one that already had a
// filter takes the new bits at its size, and is rebuilt at least twice as
// large only when they make it overfull, so an append mostly costs the new
// bytes alone.
func (s *session) addTrigrams(from int, scratch *[bloomBits / 64]uint64) {
	blocks := (len(s.text) + blockBytes - 1) / blockBytes
	built := len(s.blooms)
	if cap(s.blooms) < blocks {
		grown := make([]bloom, blocks)
		copy(grown, s.blooms)
		s.blooms = grown
	}
	s.blooms = s.blooms[:blocks]
	first := max(0, from-2)
	lo := first / blockBytes
	if lo > 0 && first-lo*blockBytes < bloomTail {
		lo--
	}
	for b := lo; b < blocks; b++ {
		start, end := s.trigramRange(b)
		if b >= built {
			s.blooms[b] = s.buildBloom(start, end, bloomBits/64, scratch)
			continue
		}
		f := &s.blooms[b]
		for p := max(start, first); p < end; p++ {
			f.set(trigramBit(s.text[p], s.text[p+1], s.text[p+2]))
		}
		if f.shift > 0 && overfull(f.ones, len(f.words)*64) {
			*f = s.buildBloom(start, end, 2*len(f.words), scratch)
		}
	}
	s.addNewlines(from)
}

// trigramRange is where the trigrams of block b's filter start: inside the
// block, or within bloomTail past its end, and only where three bytes follow.
func (s *session) trigramRange(b int) (start, end int) {
	start = b * blockBytes
	end = min((b+1)*blockBytes+bloomTail, len(s.text)-2)
	return start, max(start, end)
}

// buildBloom builds the filter of the trigrams starting in [start, end): the
// smallest that foldable allows, which is the full-size filter folded as far
// as it will go. Hashing a trigram's bit shifted down k times sets the same
// bits as folding k times, and a smaller filter is never emptier, so it
// hashes straight at a size worth trying instead of at the full size: words,
// or fewer when even one bit per trigram would leave that size foldable. From
// there it folds down while foldable allows, or, if that size is already too
// full, hashes again at twice it. The words tried change only the cost, never
// the filter. The scratch is reused, so each filter is allocated once, at the
// size it keeps.
func (s *session) buildBloom(start, end, words int, scratch *[bloomBits / 64]uint64) bloom {
	words = min(words, roomFor(end-start))
	ones := s.hashTrigrams(scratch[:words], start, end)
	for words < bloomBits/64 && !foldable(ones, words*64) {
		words *= 2
		ones = s.hashTrigrams(scratch[:words], start, end)
	}
	kept := scratch[:words]
	for len(kept) > 1 {
		half := foldedOnes(kept)
		if !foldable(half, len(kept)*32) {
			break
		}
		fold(kept)
		kept, ones = kept[:len(kept)/2], half
	}
	shift := uint8(bits.TrailingZeros(uint(bloomBits / 64 / len(kept))))
	return bloom{words: append([]uint64(nil), kept...), shift: shift, ones: ones}
}

// roomFor is the size, in words, that n trigrams would leave foldable even
// were they all distinct.
func roomFor(n int) int {
	words := 1
	for words < bloomBits/64 && !foldable(n, words*64) {
		words *= 2
	}
	return words
}

// hashTrigrams sets the trigrams starting in [start, end) in a filter of
// len(buf) words and returns how many bits are set. The bits are counted
// once at the end rather than as they are set: this loop runs once per byte
// of a cold index.
func (s *session) hashTrigrams(buf []uint64, start, end int) int {
	clear(buf)
	shift := bits.TrailingZeros(uint(bloomBits / 64 / len(buf)))
	for p := start; p < end; p++ {
		bit := trigramBit(s.text[p], s.text[p+1], s.text[p+2]) >> shift
		buf[bit/64] |= 1 << (bit % 64)
	}
	ones := 0
	for _, w := range buf {
		ones += bits.OnesCount64(w)
	}
	return ones
}

// pairs ORs each pair of neighbouring bits of w into one, packing the 32
// results into the low half: bit i of the result is bits 2i and 2i+1 of w.
func pairs(w uint64) uint64 {
	x := (w | w>>1) & 0x5555555555555555
	x = (x | x>>1) & 0x3333333333333333
	x = (x | x>>2) & 0x0f0f0f0f0f0f0f0f
	x = (x | x>>4) & 0x00ff00ff00ff00ff
	x = (x | x>>8) & 0x0000ffff0000ffff
	return (x | x>>16) & 0x00000000ffffffff
}

// foldedOnes is how many bits the filter would have set folded in half.
func foldedOnes(words []uint64) int {
	n := 0
	for _, w := range words {
		n += bits.OnesCount64(pairs(w))
	}
	return n
}

// fold halves the filter in place into the first half of words. Word j of
// the half is words 2j and 2j+1 folded, so writing it never overwrites a
// word still to be read.
func fold(words []uint64) {
	for j := range len(words) / 2 {
		words[j] = pairs(words[2*j]) | pairs(words[2*j+1])<<32
	}
}

// addNewlines extends the running turn count over text appended at from.
// Entry i counts the turns starting before byte i*newlineStep; the entries
// at or after from's segment are recomputed from the one before them.
func (s *session) addNewlines(from int) {
	segments := len(s.text)/newlineStep + 1
	if cap(s.newlines) < segments {
		grown := make([]int32, segments)
		copy(grown, s.newlines)
		s.newlines = grown
	}
	s.newlines = s.newlines[:segments]
	for i := max(1, from/newlineStep); i < segments; i++ {
		s.newlines[i] = s.newlines[i-1] + int32(turnStarts(s.text, (i-1)*newlineStep, i*newlineStep))
	}
}

// rebuildBlooms recomputes every filter, which a trim needs: bits cannot be
// taken back one by one.
func (s *session) rebuildBlooms(scratch *[bloomBits / 64]uint64) {
	// A trim leaves fewer blocks: clear the old filters so the ones past
	// the new end do not stay reachable through the backing array.
	clear(s.blooms)
	s.blooms = s.blooms[:0]
	s.newlines = s.newlines[:0]
	s.addTrigrams(0, scratch)
}
