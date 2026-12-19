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
