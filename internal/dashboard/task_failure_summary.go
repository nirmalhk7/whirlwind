package dashboard

import (
	"fmt"
	"strings"
)

func writeTaskError(text *strings.Builder, label, message string) {
	if summary := failingTestSummary(message); summary != "" {
		fmt.Fprintf(text, "Failing test: %s\n", summary)
	}
	fmt.Fprintf(text, "%s: %s\n\n", label, message)
}

func failingTestSummary(message string) string {
	if !isCodingHookFailure(message) {
		return ""
	}
	lines := strings.Split(stripANSI(message), "\n")
	failIndex, failLine := findFailLine(lines)
	if failIndex < 0 {
		return ""
	}
	parts := []string{"FAIL " + failLine}
	if title := followingTestName(lines[failIndex+1:]); title != "" {
		parts = append(parts, title)
	}
	if detail := followingFailureDetail(lines[failIndex+1:]); detail != "" {
		parts = append(parts, detail)
	}
	return truncateSummary(strings.Join(parts, " — "), 220)
}

func isCodingHookFailure(message string) bool {
	return strings.Contains(message, "sandbox pre_coding hook failed:") || strings.Contains(message, "sandbox post_coding hook failed:")
}

func findFailLine(lines []string) (int, string) {
	for index, line := range lines {
		line = strings.TrimSpace(line)
		if line == "FAIL" {
			return index, line
		}
		if strings.HasPrefix(line, "FAIL ") {
			return index, strings.TrimSpace(strings.TrimPrefix(line, "FAIL "))
		}
	}
	return -1, ""
}

func followingTestName(lines []string) string {
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "FAIL ") || strings.HasPrefix(line, "PASS ") {
			continue
		}
		if strings.HasPrefix(line, "●") || strings.HasPrefix(line, "❯") {
			return strings.TrimSpace(strings.TrimLeft(line, "●❯"))
		}
		if isTestName(line) {
			return line
		}
	}
	return ""
}

func followingFailureDetail(lines []string) string {
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if isFailureDetail(line) {
			return line
		}
	}
	return ""
}

func isTestName(line string) bool {
	return strings.HasPrefix(line, "› ") || strings.Contains(line, " › ") || strings.HasPrefix(line, "renders ") || strings.HasPrefix(line, "should ") || strings.HasPrefix(line, "test ")
}

func isFailureDetail(line string) bool {
	lower := strings.ToLower(line)
	for _, marker := range []string{"expect(", "assertionerror", "typeerror", "referenceerror", "cannot read properties", "expected", "received", "timeout", "timed out", "must be", "to equal", "to be"} {
		if strings.Contains(lower, marker) {
			return true
		}
	}
	return false
}

func truncateSummary(value string, limit int) string {
	runes := []rune(value)
	if len(runes) <= limit {
		return value
	}
	return string(runes[:limit-1]) + "…"
}

func stripANSI(value string) string {
	var result strings.Builder
	for i := 0; i < len(value); i++ {
		if value[i] != '\x1b' || i+1 >= len(value) || value[i+1] != '[' {
			result.WriteByte(value[i])
			continue
		}
		i += 2
		for i < len(value) && (value[i] < 0x40 || value[i] > 0x7e) {
			i++
		}
	}
	return result.String()
}
