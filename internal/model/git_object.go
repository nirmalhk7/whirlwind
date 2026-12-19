package model

// ValidGitObjectID reports whether value is a full SHA-1 or SHA-256 Git
// object ID. Abbreviated IDs are never sufficient for persisted receipts.
func ValidGitObjectID(value string) bool {
	if len(value) != 40 && len(value) != 64 {
		return false
	}
	for _, char := range value {
		if char < '0' || char > '9' {
			if char < 'a' || char > 'f' {
				return false
			}
		}
	}
	return true
}
