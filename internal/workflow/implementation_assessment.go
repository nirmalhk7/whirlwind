package workflow

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"path"
	"sort"
	"strings"

	ctxengine "whirlwind/internal/context"
	"whirlwind/internal/model"
)

const implementationAssessmentNeedsRepairReason = "implementation assessment is missing, uncertain, or lacks valid complete-source citations"

func implementationAssessmentRejection(candidate model.Direction, snapshot discoverySnapshot) (model.Direction, string) {
	state := candidate.ImplementationState
	if state != "already_implemented" && state != "not_established" {
		return candidate, implementationAssessmentNeedsRepairReason
	}
	if strings.TrimSpace(candidate.ImplementationExplanation) == "" || len(candidate.ImplementationExplanation) > 2000 {
		return candidate, implementationAssessmentNeedsRepairReason
	}
	codeCitations := 0
	validated := make([]model.ImplementationCitation, 0, len(candidate.ImplementationCitations))
	if len(candidate.ImplementationCitations) == 0 || len(candidate.ImplementationCitations) > 12 {
		return candidate, implementationAssessmentNeedsRepairReason
	}
	for _, citation := range candidate.ImplementationCitations {
		switch citation.Kind {
		case "code":
			if !validImplementationCodeCitation(citation, snapshot.implementationContext.Sources) {
				return candidate, implementationAssessmentNeedsRepairReason
			}
			codeCitations++
		case "commit":
			if !validImplementationCommitCitation(citation, snapshot.implementationContext.Commits) {
				return candidate, implementationAssessmentNeedsRepairReason
			}
		default:
			return candidate, implementationAssessmentNeedsRepairReason
		}
		validated = append(validated, citation)
	}
	if codeCitations == 0 {
		return candidate, implementationAssessmentNeedsRepairReason
	}
	candidate.ImplementationCitations = validated
	if state == "not_established" {
		if !validatedAbsenceCoverage(candidate, snapshot, validated) {
			return candidate, implementationAssessmentNeedsRepairReason
		}
		return candidate, ""
	}
	for _, citation := range validated {
		if citation.Kind == "code" {
			candidate.Evidence = append(candidate.Evidence, model.EvidenceRef{
				Kind: "implementation_code", Ref: citation.Ref, Revision: citation.Revision,
				Summary: fmt.Sprintf("Current source lines %d-%d", citation.StartLine, citation.EndLine),
			})
		} else {
			candidate.Evidence = append(candidate.Evidence, model.EvidenceRef{
				Kind: "implementation_commit", Ref: citation.Ref,
				Revision: snapshot.Commit, Summary: "Reachable commit in pinned repository history",
			})
		}
	}
	sort.Slice(candidate.Evidence, func(i, j int) bool {
		return candidate.Evidence[i].Kind+":"+candidate.Evidence[i].Ref < candidate.Evidence[j].Kind+":"+candidate.Evidence[j].Ref
	})
	return candidate, "repository already implements the proposed behavior and mechanism"
}

func validatedAbsenceCoverage(candidate model.Direction, snapshot discoverySnapshot, citations []model.ImplementationCitation) bool {
	repository := snapshot.implementationContext
	relevant := make(map[string]bool)
	for _, evidence := range candidate.Evidence {
		if evidence.Kind == "code" && evidence.Ref != "" && ctxengine.IsSourcePath(evidence.Ref) && !implementationTestPath(evidence.Ref) {
			relevant[evidence.Ref] = true
		}
	}
	identifiers := append(append([]string{}, candidate.Components...), candidate.Scope...)
	for path := range candidateSourcePaths(candidate, snapshot.Files, repository) {
		if ctxengine.IsSourcePath(path) && !implementationTestPath(path) && matchesImplementationIdentifier(path, identifiers) {
			relevant[path] = true
		}
	}
	if len(relevant) == 0 {
		return false
	}
	cited := make(map[string]bool)
	for _, citation := range citations {
		if citation.Kind == "commit" {
			continue
		}
		if citation.Kind != "code" || !meaningfulImplementationCitation(citation, repository.Sources) {
			return false
		}
		if relevant[citation.Ref] {
			cited[citation.Ref] = true
		}
	}
	for path := range relevant {
		if !cited[path] {
			return false
		}
		complete := false
		for _, source := range repository.Sources {
			if source.Path == path && source.Complete {
				complete = true
				break
			}
		}
		if !complete {
			return false
		}
	}
	return true
}

func candidateSourcePaths(candidate model.Direction, files map[string]string, repository ideationRepositoryContext) map[string]bool {
	paths := make(map[string]bool)
	for path := range files {
		if ctxengine.IsSourcePath(path) && !implementationTestPath(path) {
			paths[path] = true
		}
	}
	for _, source := range repository.Sources {
		if source.Path != "" && ctxengine.IsSourcePath(source.Path) && !implementationTestPath(source.Path) {
			paths[source.Path] = true
		}
	}
	for _, evidence := range candidate.Evidence {
		if evidence.Kind == "code" && ctxengine.IsSourcePath(evidence.Ref) && !implementationTestPath(evidence.Ref) {
			paths[evidence.Ref] = true
		}
	}
	return paths
}

func meaningfulImplementationCitation(citation model.ImplementationCitation, sources []ideationRepositorySource) bool {
	for _, source := range sources {
		if source.Path != citation.Ref || !source.Complete || source.Revision != citation.Revision {
			continue
		}
		lines := strings.Split(source.Content, "\n")
		if citation.StartLine < 1 || citation.EndLine > len(lines) || citation.EndLine < citation.StartLine {
			return false
		}
		return meaningfulImplementationQuote(strings.Join(lines[citation.StartLine-1:citation.EndLine], "\n"))
	}
	return false
}

func matchesImplementationIdentifier(source string, identifiers []string) bool {
	cleanSource := path.Clean(strings.TrimSpace(source))
	base := strings.TrimSuffix(path.Base(cleanSource), path.Ext(cleanSource))
	stemPath := path.Join(path.Dir(cleanSource), base)
	for _, raw := range identifiers {
		identifier := strings.Trim(strings.TrimSpace(raw), "./")
		if identifier == "" {
			continue
		}
		identifier = path.Clean(identifier)
		if identifier == cleanSource || identifier == stemPath || identifier == path.Dir(cleanSource) || identifier == base || strings.HasPrefix(cleanSource, strings.TrimSuffix(identifier, "/")+"/") {
			return true
		}
	}
	return false
}

func meaningfulImplementationQuote(quote string) bool {
	for _, line := range strings.Split(quote, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "//") || strings.HasPrefix(line, "/*") || strings.HasPrefix(line, "*") || line == "}" || line == "{" {
			continue
		}
		if strings.HasPrefix(line, "package ") {
			continue
		}
		return true
	}
	return false
}

func validImplementationCodeCitation(citation model.ImplementationCitation, sources []ideationRepositorySource) bool {
	if citation.Ref == "" || citation.Revision == "" || citation.StartLine < 1 || citation.EndLine < citation.StartLine || citation.EndLine-citation.StartLine > 40 || len(citation.Quote) == 0 && citation.QuoteHash == "" || len(citation.Quote) > 4000 {
		return false
	}
	if !ctxengine.IsSourcePath(citation.Ref) || implementationTestPath(citation.Ref) {
		return false
	}
	for _, source := range sources {
		if source.Path != citation.Ref || !source.Complete || source.Revision != citation.Revision {
			continue
		}
		lines := strings.Split(source.Content, "\n")
		if citation.EndLine > len(lines) {
			return false
		}
		quoted := strings.Join(lines[citation.StartLine-1:citation.EndLine], "\n")
		if citation.Quote != "" {
			return quoted == citation.Quote
		}
		digest := sha256.Sum256([]byte(quoted))
		return citation.QuoteHash != "" && citation.QuoteHash == hex.EncodeToString(digest[:])
	}
	return false
}

func implementationTestPath(source string) bool {
	base := strings.ToLower(path.Base(source))
	if strings.Contains(base, ".test.") || strings.Contains(base, ".spec.") || strings.HasPrefix(base, "test_") || strings.HasSuffix(base, "_test.go") {
		return true
	}
	for _, segment := range strings.Split(strings.ToLower(path.Dir(source)), "/") {
		if segment == "test" || segment == "tests" || segment == "__tests__" {
			return true
		}
	}
	return false
}

func validImplementationCommitCitation(citation model.ImplementationCitation, commits []ideationRepositoryCommit) bool {
	if citation.Ref == "" || citation.Revision != "" || citation.StartLine != 0 || citation.EndLine != 0 || citation.Quote != "" || citation.QuoteHash != "" {
		return false
	}
	for _, commit := range commits {
		if citation.Ref == commit.Revision {
			return true
		}
	}
	return false
}
