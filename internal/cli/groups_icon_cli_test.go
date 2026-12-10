package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestGroupIconCLI(t *testing.T) {
	groupsHome(t)
	if _, err := addGroup("Gemini Pool", []string{"models=a/m", "icon=gemini-color"}); err != nil {
		t.Fatal(err)
	}
	if gs := storedGroups(t); len(gs) != 1 || gs[0]["icon"] != "gemini-color" {
		t.Fatalf("stored: %v", gs)
	}
	out, err := stdoutOf(t, func() error { return groupCmd([]string{"group", "gemini-pool"}) })
	if err != nil || !strings.Contains(out, "icon") || !strings.Contains(out, "gemini-color") {
		t.Fatalf("show: %v\n%s", err, out)
	}

	// Setting from a picture file on disk stores it as file:<hash>.<ext>
	pic := filepath.Join(t.TempDir(), "logo.png")
	if err := os.WriteFile(pic, []byte("\x89PNG\r\n\x1a\n00000000cliicon"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := groupCmd([]string{"group", "set", "gemini-pool", "icon=" + pic}); err != nil {
		t.Fatal(err)
	}
	if gs := storedGroups(t); !strings.HasPrefix(gs[0]["icon"].(string), "file:") {
		t.Fatalf("file icon: %v", gs[0]["icon"])
	}

	// Forged traversal icon is rejected
	if err := groupCmd([]string{"group", "set", "gemini-pool", "icon=file:../secret.png"}); err == nil {
		t.Fatalf("expected error for forged file: icon")
	}

	// Clearing with icon= restores automatic mode and hides the icon row
	if err := groupCmd([]string{"group", "set", "gemini-pool", "icon="}); err != nil {
		t.Fatal(err)
	}
	if gs := storedGroups(t); gs[0]["icon"] != nil {
		t.Fatalf("cleared: %v", gs)
	}
	out, _ = stdoutOf(t, func() error { return groupCmd([]string{"group", "gemini-pool"}) })
	if strings.Contains(out, "\n  icon ") {
		t.Fatalf("a group without an explicit icon shows one:\n%s", out)
	}
}
