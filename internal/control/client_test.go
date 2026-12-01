package control

import (
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func TestSocketPathStateDirectoryAliases(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(root, "state alias")
	if err := os.Symlink(root, alias); err != nil {
		t.Fatal(err)
	}
	data := filepath.Join(root, "new state", "nested")
	aliasedData := filepath.Join(alias, "new state", "nested")
	sum := sha256.Sum256([]byte(data))
	want := fmt.Sprintf("/tmp/whirlwind-%d/%x.sock", os.Getuid(), sum[:8])

	if got := SocketPath(aliasedData); got != want {
		t.Errorf("before state creation: got %q, want %q", got, want)
	}
	if err := os.MkdirAll(aliasedData, 0700); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{aliasedData, data} {
		if got := SocketPath(path); got != want {
			t.Errorf("SocketPath(%q) = %q, want %q", path, got, want)
		}
	}
	if got := SocketPath(filepath.Join(root, "other state")); got == want {
		t.Errorf("distinct state directory shares endpoint %q", got)
	}
}
