package provider

import (
	"os"
	"path/filepath"
	"testing"
)

func TestRPCCloseAllowsEOFShutdown(t *testing.T) {
	dir := t.TempDir()
	rpc, err := Start(t.Context(), []string{"sh", "-c", "cat >/dev/null; touch finished"}, dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err = rpc.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err = os.Stat(filepath.Join(dir, "finished")); err != nil {
		t.Fatal(err)
	}
}
