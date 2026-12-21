package context

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf8"
)

const DefaultInputAllowance = 32768

type PackRequest struct {
	Required       string
	Advisory       string
	Query          string
	Role           string
	PolicyHash     string
	MaxInputTokens int
	Additional     []Entry
}

type ContextPack struct {
	ID               string   `json:"id"`
	Commit           string   `json:"commit"`
	Role             string   `json:"role"`
	PolicyHash       string   `json:"policy_hash"`
	Prompt           string   `json:"-"`
	AdvisoryIncluded bool     `json:"-"`
	EstimatedTokens  int      `json:"estimated_tokens"`
	CountMethod      string   `json:"count_method"`
	Included         []string `json:"included"`
	Omitted          []string `json:"omitted"`
}

type packPayload struct {
	Commit  string   `json:"commit"`
	Role    string   `json:"role"`
	Policy  string   `json:"policy_hash"`
	Files   []Entry  `json:"files"`
	Omitted []string `json:"omitted"`
}

// Pack reserves mandatory instructions first, then fits source excerpts into a
// conservative UTF-8-byte estimate. This is not a provider tokenizer guarantee.
func (i Index) Pack(request PackRequest) (ContextPack, error) {
	limit := request.MaxInputTokens
	if limit <= 0 {
		limit = DefaultInputAllowance
	}
	pack := ContextPack{Commit: i.Commit, Role: request.Role, PolicyHash: request.PolicyHash, CountMethod: "utf8_bytes_upper_estimate", Included: []string{}, Omitted: []string{}}
	selected := packPayload{i.Commit, request.Role, request.PolicyHash, []Entry{}, []string{}}
	const contextHeader = "\nSelected repository context (excerpts; read referenced files for omitted content):\n"
	emptyPayload, _ := json.Marshal(selected)
	remaining := limit - len(request.Required) - len(contextHeader) - len(emptyPayload)
	if remaining < 0 {
		return pack, errors.New("required instructions exceed context input allowance; increase context_input_tokens or reduce task scope")
	}
	advisory := ""
	if len(request.Advisory) <= remaining {
		advisory = request.Advisory
		remaining -= len(advisory)
		pack.AdvisoryIncluded = advisory != ""
	}
	entries := packEntries(i, request)
	seen := map[string]bool{}
	originalText := map[string]string{}
	for _, entry := range entries {
		if seen[entry.Path] {
			continue
		}
		seen[entry.Path] = true
		originalText[entry.Path] = entry.Text
		entry.Vector = nil
		entry.Text = utf8Prefix(entry.Text, 12000)
		// Bound redundant index metadata as well as source text.
		entry.TODOs = nil
		entry.ActionMarkers = nil
		entry.Symbols = nil
		entry.Dependencies = nil
		original := i.Files[entry.Path].Text
		if original == "" {
			original = entry.Text
		}
		size, included := fitPackEntry(&selected, entry, len(original), remaining)
		remaining -= size
		if included {
			pack.Included = append(pack.Included, entry.Path)
		}
	}
	raw, _ := json.Marshal(selected)
	prompt := request.Required + advisory + contextHeader + string(raw)
	if len(prompt) > limit {
		return ContextPack{}, errors.New("serialized context exceeds context input allowance")
	}
	if !utf8.ValidString(prompt) {
		return ContextPack{}, errors.New("serialized context is not valid UTF-8")
	}
	pack.Prompt = prompt
	pack.EstimatedTokens = len(prompt)
	// Stored provenance is complete even when its full path list cannot fit the prompt.
	retained := map[string]string{}
	for _, entry := range selected.Files {
		retained[entry.Path] = entry.Text
	}
	for path, original := range originalText {
		text, present := retained[path]
		if !present || text != original {
			pack.Omitted = append(pack.Omitted, path)
		}
	}
	slices.Sort(pack.Omitted)
	sum := sha256.Sum256([]byte(pack.Prompt))
	pack.ID = hex.EncodeToString(sum[:])
	return pack, nil
}

func packEntries(index Index, request PackRequest) []Entry {
	entries := append(index.Search(request.Query, 12), request.Additional...)
	dirs := map[string]bool{}
	for _, entry := range entries {
		dirs[filepath.Dir(entry.Path)] = true
	}
	keys := slices.AppendSeq(make([]string, 0, len(index.Files)), maps.Keys(index.Files))
	slices.Sort(keys)
	for _, key := range keys {
		entry := index.Files[key]
		if (dirs[filepath.Dir(key)] && len(entry.Tests) > 0) || slices.Contains([]string{"go.mod", "package.json"}, key) {
			entries = append(entries, entry)
		}
	}
	return entries
}

// Each array starts empty. An added element consumes its encoded length and
// a comma when the array already holds an element.
func arrayElementSize(encodedBytes, previousElements int) int {
	if previousElements > 0 {
		return encodedBytes + 1
	}
	return encodedBytes
}

func fitPackEntry(selected *packPayload, entry Entry, originalLength, remaining int) (int, bool) {
	raw, _ := json.Marshal(entry)
	fileSize := arrayElementSize(len(raw), len(selected.Files))
	if fileSize <= remaining && len(entry.Text) >= originalLength {
		selected.Files = append(selected.Files, entry)
		return fileSize, true
	}

	path, _ := json.Marshal(entry.Path)
	pathSize := arrayElementSize(len(path), len(selected.Omitted))
	if pathSize > remaining {
		return 0, false
	}
	if fileSize > remaining {
		entry, fileSize = truncatePackEntry(entry, len(selected.Files), remaining-pathSize)
	} else if fileSize > remaining-pathSize {
		return 0, false
	}
	selected.Omitted = append(selected.Omitted, entry.Path)
	if fileSize > 0 {
		selected.Files = append(selected.Files, entry)
	}
	return fileSize + pathSize, fileSize > 0
}

func truncatePackEntry(entry Entry, previousFiles, remaining int) (Entry, int) {
	text := entry.Text
	entry.Text = ""
	empty, _ := json.Marshal(entry)
	// The empty text field already accounts for its two quotation marks.
	fixedSize := arrayElementSize(len(empty)-2, previousFiles)
	lo, hi := 0, len(text)
	for lo < hi {
		mid := (lo + hi + 1) / 2
		raw, _ := json.Marshal(utf8Prefix(text, mid))
		if fixedSize+len(raw) <= remaining {
			lo = mid
		} else {
			hi = mid - 1
		}
	}
	entry.Text = utf8Prefix(text, lo)
	raw, _ := json.Marshal(entry.Text)
	size := fixedSize + len(raw)
	if lo == 0 || size > remaining {
		return entry, 0
	}
	return entry, size
}

func utf8Prefix(value string, limit int) string {
	value = value[:min(len(value), max(0, limit))]
	for len(value) > 0 && !utf8.ValidString(value) {
		value = value[:len(value)-1]
	}
	return strings.ToValidUTF8(value, "")
}
