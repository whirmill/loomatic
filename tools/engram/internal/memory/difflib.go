package memory

// difflib.SequenceMatcher(None, a, b).ratio() on str (code points), autojunk included, as the doctor and save's
// related notes compare titles.

type block struct{ a, b, size int }

// ratio is 2*M/T: M the characters of the matching blocks, T both lengths.
func ratio(first, second string) float64 {
	a, b := []rune(first), []rune(second)
	if len(a)+len(b) == 0 {
		return 1.0
	}
	matches := 0
	for _, m := range matchingBlocks(a, b) {
		matches += m.size
	}
	return 2.0 * float64(matches) / float64(len(a)+len(b))
}

// b2j maps each character of b to its indices, popular ones removed (autojunk: b of 200 or more, a character in
// more than 1% + 1 of it).
func b2jOf(b []rune) map[rune][]int {
	b2j := map[rune][]int{}
	for index, r := range b {
		b2j[r] = append(b2j[r], index)
	}
	if n := len(b); n >= 200 {
		limit := n/100 + 1
		for r, indices := range b2j {
			if len(indices) > limit {
				delete(b2j, r)
			}
		}
	}
	return b2j
}

// longestMatch is find_longest_match(alo, ahi, blo, bhi) without isjunk: popular characters are absent from b2j and
// only join a match by its extension, as in difflib.
func longestMatch(a, b []rune, b2j map[rune][]int, alo, ahi, blo, bhi int) block {
	besti, bestj, bestsize := alo, blo, 0
	j2len := map[int]int{}
	for i := alo; i < ahi; i++ {
		newj2len := map[int]int{}
		for _, j := range b2j[a[i]] {
			if j < blo {
				continue
			}
			if j >= bhi {
				break
			}
			k := j2len[j-1] + 1
			newj2len[j] = k
			if k > bestsize {
				besti, bestj, bestsize = i-k+1, j-k+1, k
			}
		}
		j2len = newj2len
	}
	// Extended over equal non-junk characters (the popular ones autojunk left out of b2j), backward then forward.
	for besti > alo && bestj > blo && a[besti-1] == b[bestj-1] {
		besti, bestj, bestsize = besti-1, bestj-1, bestsize+1
	}
	for besti+bestsize < ahi && bestj+bestsize < bhi && a[besti+bestsize] == b[bestj+bestsize] {
		bestsize++
	}
	return block{besti, bestj, bestsize}
}

// matchingBlocks is get_matching_blocks without the sentinel, adjacent blocks merged.
func matchingBlocks(a, b []rune) []block {
	b2j := b2jOf(b)
	type span struct{ alo, ahi, blo, bhi int }
	queue := []span{{0, len(a), 0, len(b)}}
	var found []block
	for len(queue) > 0 {
		s := queue[len(queue)-1]
		queue = queue[:len(queue)-1]
		m := longestMatch(a, b, b2j, s.alo, s.ahi, s.blo, s.bhi)
		if m.size == 0 {
			continue
		}
		found = append(found, m)
		if s.alo < m.a && s.blo < m.b {
			queue = append(queue, span{s.alo, m.a, s.blo, m.b})
		}
		if m.a+m.size < s.ahi && m.b+m.size < s.bhi {
			queue = append(queue, span{m.a + m.size, s.ahi, m.b + m.size, s.bhi})
		}
	}
	// sorted, then adjacent ones merged (the total size is what ratio needs; the merge keeps parity anyway)
	for i := 1; i < len(found); i++ {
		for j := i; j > 0 && (found[j].a < found[j-1].a || found[j].a == found[j-1].a && found[j].b < found[j-1].b); j-- {
			found[j], found[j-1] = found[j-1], found[j]
		}
	}
	var merged []block
	for _, m := range found {
		if n := len(merged); n > 0 && merged[n-1].a+merged[n-1].size == m.a && merged[n-1].b+merged[n-1].size == m.b {
			merged[n-1].size += m.size
			continue
		}
		merged = append(merged, m)
	}
	return merged
}
