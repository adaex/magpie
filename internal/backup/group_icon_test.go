package backup

import (
	"bytes"
	"os"
	"strings"
	"testing"

	"github.com/yetone/magpie/internal/provider"
)

// A routing group's uploaded picture ("file:<hash>.<ext>") is collected into
// Bundle.Icons even when no provider references it, and restored alongside
// the group on another machine.
func TestBackupCollectAndRestoreGroupFileIcon(t *testing.T) {
	home(t)
	png := []byte("\x89PNG\r\n\x1a\n00000000groupicon")
	iconRef, err := provider.StoreIcon(png)
	if err != nil {
		t.Fatal(err)
	}
	iconFile := strings.TrimPrefix(iconRef, "file:")
	if err := provider.Save(provider.Provider{
		ID: "relay-a", Name: "Relay A", Icon: "openai", Key: "k1",
		Chat: "http://127.0.0.1:1/v1", Models: []string{"gemini-2.5-pro"},
	}); err != nil {
		t.Fatal(err)
	}
	if err := provider.SaveGroup(provider.Group{
		ID: "gemini-pool", Name: "Gemini Pool", Icon: iconRef,
		Members: []string{"relay-a/gemini-2.5-pro"},
	}); err != nil {
		t.Fatal(err)
	}

	b, err := Collect(false, "test")
	if err != nil {
		t.Fatal(err)
	}
	if got := b.Icons[iconFile]; !bytes.Equal(got, png) {
		t.Fatalf("Bundle.Icons[%q] = %q, want %q", iconFile, got, png)
	}

	// Restore into a clean machine
	home(t)
	res, err := Restore(b, Parts{Providers: true})
	if err != nil || res.Added != 1 {
		t.Fatalf("Restore: %+v %v", res, err)
	}
	disk, err := os.ReadFile(provider.IconFile(iconFile))
	if err != nil || !bytes.Equal(disk, png) {
		t.Fatalf("restored icon file: %v %q", err, disk)
	}
	gs, err := provider.StoredGroups()
	if err != nil || len(gs) != 1 || gs[0].Icon != iconRef {
		t.Fatalf("restored groups: %+v %v", gs, err)
	}
}
