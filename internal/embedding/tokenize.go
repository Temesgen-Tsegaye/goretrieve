// Package embedding provides local, dependency-free text feature extraction
// and an Embedder implementation used when no hosted or local model server is
// configured.
package embedding

import (
	"strings"
	"unicode"
)

// Stopwords is a small English stopword list used by keyword retrieval. It is
// intentionally conservative: content words are never removed.
var Stopwords = map[string]struct{}{
	"a": {}, "an": {}, "and": {}, "are": {}, "as": {}, "at": {}, "be": {},
	"but": {}, "by": {}, "for": {}, "from": {}, "has": {}, "have": {}, "he": {},
	"her": {}, "his": {}, "i": {}, "if": {}, "in": {}, "into": {}, "is": {},
	"it": {}, "its": {}, "of": {}, "on": {}, "or": {}, "our": {}, "she": {},
	"that": {}, "the": {}, "their": {}, "them": {}, "then": {}, "there": {},
	"these": {}, "they": {}, "this": {}, "to": {}, "was": {}, "we": {},
	"were": {}, "what": {}, "when": {}, "which": {}, "who": {}, "will": {},
	"with": {}, "you": {}, "your": {},
}

// Words splits text into lowercase word tokens. Latin/Cyrillic/Greek words are
// kept whole; CJK and other scripts without spaces contribute one token per
// rune so they remain searchable.
func Words(text string) []string {
	text = strings.ToLower(text)
	out := make([]string, 0, len(text)/6)
	var buf []rune
	flush := func() {
		if len(buf) == 0 {
			return
		}
		if len(buf) == 1 && isCJK(buf[0]) {
			out = append(out, string(buf))
		} else {
			out = append(out, string(buf))
		}
		buf = buf[:0]
	}
	for _, r := range text {
		switch {
		case unicode.IsLetter(r) || unicode.IsDigit(r):
			if isCJK(r) {
				flush()
				out = append(out, string(r))
				continue
			}
			buf = append(buf, r)
		default:
			flush()
		}
	}
	flush()
	return out
}

// Features returns unigram words plus adjacent bigrams. Bigrams give the local
// embedder a small amount of phrase sensitivity without external models.
func Features(text string) []string {
	words := Words(text)
	if len(words) == 0 {
		return nil
	}
	out := make([]string, 0, len(words)+len(words)-1)
	out = append(out, words...)
	for i := 0; i+1 < len(words); i++ {
		out = append(out, words[i]+" "+words[i+1])
	}
	return out
}

// QueryTerms returns deduplicated, stopword-filtered words for BM25 scoring.
func QueryTerms(text string) []string {
	words := Words(text)
	seen := make(map[string]struct{}, len(words))
	out := make([]string, 0, len(words))
	for _, w := range words {
		if _, stop := Stopwords[w]; stop {
			continue
		}
		if len(w) == 1 && w[0] < 0x80 {
			continue
		}
		if _, ok := seen[w]; ok {
			continue
		}
		seen[w] = struct{}{}
		out = append(out, w)
	}
	return out
}

func isCJK(r rune) bool {
	return unicode.In(r, unicode.Han, unicode.Hiragana, unicode.Katakana, unicode.Hangul)
}
