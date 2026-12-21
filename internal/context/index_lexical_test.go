package context

import (
	"cmp"
	"fmt"
	"math/rand/v2"
	"reflect"
	"slices"
	"strings"
	"testing"
)

func TestLexicalSearchMatchesOriginalRanking(t *testing.T) {
	random := rand.New(rand.NewPCG(199, 732))
	parts := []string{"a", "aa", "aaa", "GoGo", "İ", "K", "café", "森林", "\xff", "\xc2", "\uFFFD", " ", "\t", "\u2003"}
	mixed := func(maximum int) string {
		var text strings.Builder
		for range random.IntN(maximum) {
			text.WriteString(parts[random.IntN(len(parts))])
		}
		return text.String()
	}
	for sample := range 1500 {
		idx := Index{Files: make(map[string]Entry)}
		for n := range 1 + random.IntN(20) {
			path := fmt.Sprintf("%02d/%s", n, mixed(8))
			idx.Files[path] = Entry{Path: path, Text: mixed(90), Symbols: []string{mixed(8), mixed(8)}}
		}
		query := mixed(18) + " " + parts[sample%len(parts)] + " aaa aaa"
		limit := random.IntN(26) - 1
		assertOriginalLexicalRanking(t, idx, query, limit)
	}
}

func TestLexicalSearchKeepsSubstringAndOversizeSemantics(t *testing.T) {
	index := Index{Files: map[string]Entry{
		"a": {Path: "a/aa", Text: strings.Repeat("Aİa\xffK", maxSourceBlobBytes/4)},
		"b": {Path: "b/aa", Text: "AAAAAA Aİa\xffK", Symbols: []string{"É", "AA"}},
		"c": {Path: "c/aa", Text: "AAAAAA Aİa\xffK", Symbols: []string{"É", "AA"}},
	}}
	for _, query := range []string{"aa i", "aaa aaa", "aİa \xffK", "AAA", "É", "\xff\xff", ""} {
		assertOriginalLexicalRanking(t, index, query, 12)
	}
}

func assertOriginalLexicalRanking(t *testing.T, index Index, query string, limit int) {
	t.Helper()
	words := strings.Fields(strings.ToLower(query))
	type hit struct {
		entry Entry
		score int
	}
	hits := []hit{}
	for _, entry := range index.Files {
		haystack := strings.ToLower(entry.Path + " " + strings.Join(entry.Symbols, " "))
		text := strings.ToLower(entry.Text)
		score := 0
		for _, word := range words {
			if len(word) >= 3 {
				if strings.Contains(haystack, word) {
					score += 5
				}
				score += strings.Count(text, word)
			}
		}
		if score > 0 {
			hits = append(hits, hit{entry, score})
		}
	}
	slices.SortFunc(hits, func(a, b hit) int {
		return cmp.Or(cmp.Compare(b.score, a.score), strings.Compare(a.entry.Path, b.entry.Path))
	})
	want := []Entry{}
	for _, match := range hits[:min(max(0, limit), len(hits))] {
		want = append(want, match.entry)
	}
	if got := index.Search(query, limit); !reflect.DeepEqual(got, want) {
		t.Fatalf("query %q with limit %d produced %v, want %v", query, limit, got, want)
	}
}
