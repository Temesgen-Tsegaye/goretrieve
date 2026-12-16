package embedding

import (
	"math"
	"testing"
)

func cosine(a, b []float32) float64 {
	var dot, na, nb float64
	for i := range a {
		dot += float64(a[i]) * float64(b[i])
		na += float64(a[i]) * float64(a[i])
		nb += float64(b[i]) * float64(b[i])
	}
	if na == 0 || nb == 0 {
		return 0
	}
	return dot / (math.Sqrt(na) * math.Sqrt(nb))
}

func TestLocalEmbedderPrefersLexicalOverlap(t *testing.T) {
	e := NewLocal(256)
	vecs, err := e.Embed(t.Context(), []string{
		"employees receive twenty days of annual leave per year",
		"the annual leave policy grants twenty days of vacation",
		"quantum chromodynamics describes gluon interactions",
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(vecs) != 3 || len(vecs[0]) != 256 {
		t.Fatalf("unexpected vectors: %d x %d", len(vecs), len(vecs[0]))
	}
	related := cosine(vecs[0], vecs[1])
	unrelated := cosine(vecs[0], vecs[2])
	if related <= unrelated {
		t.Fatalf("expected related similarity %.4f > unrelated %.4f", related, unrelated)
	}
}

func TestWordsAndQueryTerms(t *testing.T) {
	words := Words("The quick, brown fox — 42 times!")
	want := []string{"the", "quick", "brown", "fox", "42", "times"}
	if len(words) != len(want) {
		t.Fatalf("words = %v, want %v", words, want)
	}
	for i := range want {
		if words[i] != want[i] {
			t.Fatalf("words[%d] = %q, want %q", i, words[i], want[i])
		}
	}
	terms := QueryTerms("What is the policy for leave leave?")
	seen := map[string]int{}
	for _, term := range terms {
		seen[term]++
	}
	if seen["leave"] != 1 {
		t.Fatalf("expected deduplicated 'leave' in %v", terms)
	}
	if _, ok := seen["the"]; ok {
		t.Fatalf("stopword should be removed: %v", terms)
	}
	cjk := QueryTerms("员工休假政策")
	if len(cjk) != 6 {
		t.Fatalf("expected per-rune CJK terms, got %v", cjk)
	}
}
