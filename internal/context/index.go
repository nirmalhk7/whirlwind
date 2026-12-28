package context

import (
	"bytes"
	"cmp"
	"context"
	"maps"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"
)

type ActionMarker struct {
	Path string `json:"path"`
	Line int    `json:"line"`
	Tag  string `json:"tag"`
	Text string `json:"text"`
}
type Entry struct {
	ActionMarkers []ActionMarker `json:"action_markers,omitempty"`
	Package       string         `json:"package,omitempty"`
	Dependencies  []string       `json:"dependencies,omitempty"`
	Tests         []string       `json:"tests,omitempty"`
	Path          string         `json:"path"`
	Text          string         `json:"text"`
	Symbols       []string       `json:"symbols"`
	TODOs         []string       `json:"todos"`
	Vector        []float64      `json:"vector,omitempty"`
}

const (
	todoMarker  = "TO" + "DO"
	fixmeMarker = "FIX" + "ME"
)

type Index struct {
	Commit              string            `json:"commit"`
	Version             int               `json:"version"`
	Files               map[string]Entry  `json:"files"`
	EmbeddingValidated  bool              `json:"embedding_validated"`
	WorkingTreeFiles    map[string]string `json:"-"`
	WorkingTreeDeleted  map[string]bool   `json:"-"`
	WorkingTreeExcluded map[string]bool   `json:"-"`
}

// IsSourcePath reports whether the path uses a language that the repository index parses for code structure.
func IsSourcePath(path string) bool {
	return slices.Contains([]string{".go", ".py", ".ts", ".tsx", ".js", ".rs", ".java", ".c", ".cpp"}, filepath.Ext(path))
}

// git runs a read-only Git query in the repository and trims its output.
func git(ctx context.Context, cwd string, args ...string) (string, error) {
	c := exec.CommandContext(ctx, "git", append([]string{"-C", cwd}, args...)...)
	b, e := c.Output()
	return strings.TrimSpace(string(b)), e
}

// Build indexes text and symbols at a Git revision, updating only changed paths and invalidating embedding approval when the commit changes.
func Build(ctx context.Context, cwd string, previous *Index, revision ...string) (Index, error) {
	ref := "HEAD"
	if len(revision) > 0 {
		ref = revision[0]
	}
	head, e := git(ctx, cwd, "rev-parse", ref)
	if e != nil {
		return Index{}, e
	}
	idx := Index{Commit: head, Version: 1, Files: map[string]Entry{}}
	var paths []byte
	if previous != nil {
		idx.Version = previous.Version
		maps.Copy(idx.Files, previous.Files)
		idx.EmbeddingValidated = previous.EmbeddingValidated
		if previous.Commit == head {
			return idx, nil
		}
		idx.Version++
		idx.EmbeddingValidated = false
		paths, e = exec.CommandContext(ctx, "git", "-C", cwd, "diff", "--no-renames", "--name-only", "-z", previous.Commit, head).Output()
	} else {
		paths, e = exec.CommandContext(ctx, "git", "-C", cwd, "ls-tree", "-r", "--name-only", "-z", head).Output()
	}
	if e != nil {
		return idx, e
	}
	changed := strings.Split(string(paths), "\x00")
	read, closeBatch := sourceReader(ctx, cwd, head, changed)
	defer closeBatch()
	for _, p := range changed {
		if p == "" {
			continue
		}
		delete(idx.Files, p)
		entry, ok := read(p)
		if err := ctx.Err(); err != nil {
			return Index{}, err
		}
		if !ok {
			continue
		}
		idx.Files[p] = entry
	}
	return idx, nil
}

// Search ranks files by query matches in paths, symbols, and source text, using path order to break ties.
func (i Index) Search(query string, limit int) []Entry {
	type hit struct {
		entry Entry
		score float64
	}
	hits := []hit{}
	words := slices.DeleteFunc(strings.Fields(strings.ToLower(query)), func(word string) bool {
		return len(word) < 3
	})
	if len(words) == 0 {
		return []Entry{}
	}
	var lowerBuffer [256]byte
	lowerText := lowerBuffer[:0]
	for _, e := range i.Files {
		var normalized []byte
		if len(e.Text) <= maxSourceBlobBytes {
			if offset := lexicalLowercaseOffset(e.Text); offset < len(e.Text) {
				lowerText = append(lowerText[:0], e.Text[:offset]...)
				lowerText = appendLowerText(lowerText, e.Text[offset:])
				normalized = lowerText
			}
		}
		score := e.searchScore(words, normalized)
		if score > 0 {
			hits = append(hits, hit{e, score})
		}
	}
	sort.Slice(hits, func(a, b int) bool {
		return cmp.Or(
			cmp.Compare(hits[b].score, hits[a].score),
			strings.Compare(hits[a].entry.Path, hits[b].entry.Path),
		) < 0
	})
	out := []Entry{}
	for _, h := range hits[:min(max(limit, 0), len(hits))] {
		out = append(out, h.entry)
	}
	return out
}

// Category selects the supported source extension with the most indexed text for comparable provider outcome routing.
func (i Index) Category() string {
	weights := map[string]int{}
	for path, entry := range i.Files {
		if IsSourcePath(path) {
			extension := filepath.Ext(path)
			weights[extension] += len(entry.Text)
		}
	}
	keys := slices.Sorted(maps.Keys(weights))
	category := "other"
	best := 0
	for _, key := range keys {
		if weights[key] > best {
			best = weights[key]
			category = key
		}
	}
	return category
}

func (e Entry) searchScore(words []string, lowerText []byte) float64 {
	score := 0.0
	hay := strings.ToLower(e.Path + " " + strings.Join(e.Symbols, " "))
	text := e.Text
	if len(text) > maxSourceBlobBytes {
		text = strings.ToLower(text)
	}
	for _, w := range words {
		if strings.Contains(hay, w) {
			score += 5
		}
		if lowerText == nil {
			score += float64(strings.Count(text, w))
		} else {
			score += float64(bytes.Count(lowerText, []byte(w)))
		}
	}
	return score
}

// lexicalLowercaseOffset locates the first byte that needs case conversion
// or Unicode decoding. A lowercase ASCII source string can be searched as is.
func lexicalLowercaseOffset(text string) int {
	for offset := 0; offset < len(text); offset++ {
		c := text[offset]
		if c >= utf8.RuneSelf || ('A' <= c && c <= 'Z') {
			return offset
		}
	}
	return len(text)
}

// appendLowerText uses the same simple Unicode mapping as strings.ToLower.
// Ranging over malformed text supplies one replacement rune per invalid byte.
func appendLowerText(dst []byte, text string) []byte {
	for _, r := range text {
		if r < utf8.RuneSelf {
			if 'A' <= r && r <= 'Z' {
				r += 'a' - 'A'
			}
			dst = append(dst, byte(r))
		} else {
			dst = utf8.AppendRune(dst, unicode.ToLower(r))
		}
	}
	return dst
}
