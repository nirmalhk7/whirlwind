package model

import (
	"fmt"
	"hash/crc32"
)

// IdeaCRC32 is a display and lookup hint. Ownership always uses full IDs.
func IdeaCRC32(id string) string {
	if id == "" {
		return ""
	}
	return fmt.Sprintf("%08x", crc32.ChecksumIEEE([]byte(id)))
}

// PlanCRC32 is the public plan reference. Older plans without an idea use their
// own durable key as the checksum input.
func PlanCRC32(ideaID, planID string) string {
	if ideaID == "" {
		return IdeaCRC32(planID)
	}
	return IdeaCRC32(ideaID)
}
