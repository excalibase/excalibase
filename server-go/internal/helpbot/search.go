package helpbot

import (
	"cmp"
	"math"
	"slices"
	"strings"
	"unicode"
)

const (
	maxSections     = 6
	maxSectionBytes = 9000

	// The usual BM25 constants: how fast a repeated word stops counting, and how much
	// a long section is discounted.
	termSaturation = 1.2
	lengthPenalty  = 0.75
	// A word in the page title or section heading says more than one in the text.
	headingWeight = 4
)

var stopWords = wordSet("a an and are as at be by can do does for from how i in is it my of on or our so that the this to use what when where which who why will with you your")

func wordSet(words string) map[string]bool {
	set := map[string]bool{}
	for _, word := range strings.Fields(words) {
		set[word] = true
	}
	return set
}

// words are the searchable words of a text, with a plural "s" dropped so that
// "backups" finds "backup".
func words(text string) []string {
	fields := strings.FieldsFunc(strings.ToLower(text), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) })
	out := make([]string, 0, len(fields))
	for _, word := range fields {
		if stopWords[word] {
			continue
		}
		if len(word) > 3 && !strings.HasSuffix(word, "ss") {
			word = strings.TrimSuffix(word, "s")
		}
		out = append(out, word)
	}
	return out
}

type entry struct {
	Section
	counts map[string]int
	length int
}

type index struct {
	entries       []entry
	documentCount map[string]int
	averageLength float64
}

func newIndex(sections []Section) *index {
	idx := &index{documentCount: map[string]int{}}
	total := 0
	for _, s := range sections {
		e := entry{Section: s, counts: map[string]int{}}
		for _, word := range words(s.Text) {
			e.counts[word]++
			e.length++
		}
		// The URL's path names the topic too ("/docs/auth/guest/").
		for _, word := range words(s.Title + " " + s.Heading + " " + strings.TrimPrefix(s.URL, docsURL)) {
			e.counts[word] += headingWeight
		}
		for word := range e.counts {
			idx.documentCount[word]++
		}
		total += e.length
		idx.entries = append(idx.entries, e)
	}
	idx.averageLength = float64(total) / float64(max(len(sections), 1))
	return idx
}

func (idx *index) score(e entry, terms []string) float64 {
	score := 0.0
	for _, term := range terms {
		count := float64(e.counts[term])
		if count == 0 {
			continue
		}
		with := float64(idx.documentCount[term])
		rarity := math.Log(1 + (float64(len(idx.entries))-with+0.5)/(with+0.5))
		norm := 1 - lengthPenalty + lengthPenalty*float64(e.length)/idx.averageLength
		score += rarity * count * (termSaturation + 1) / (count + termSaturation*norm)
	}
	return score
}

// search returns the sections that best match the question, best first.
func search(idx *index, question string) []Section {
	terms := words(question)
	slices.Sort(terms)
	terms = slices.Compact(terms)
	type hit struct {
		at    int
		score float64
	}
	var hits []hit
	for i, e := range idx.entries {
		if score := idx.score(e, terms); score > 0 {
			hits = append(hits, hit{i, score})
		}
	}
	slices.SortStableFunc(hits, func(a, b hit) int { return cmp.Compare(b.score, a.score) })
	var out []Section
	size := 0
	for _, h := range hits {
		s := idx.entries[h.at].Section
		if len(out) == maxSections || size+len(s.Text) > maxSectionBytes {
			break
		}
		size += len(s.Text)
		out = append(out, s)
	}
	return out
}
