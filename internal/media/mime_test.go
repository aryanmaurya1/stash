package media

import "testing"

func TestDotfilesPreviewAsText(t *testing.T) {
	// Older vaults hold these names without the leading dot.
	for _, name := range []string{".env", "env", ".env.local", ".gitignore", "gitignore", ".bashrc", "bashrc", ".zshrc", ".profile", ".editorconfig", "Dockerfile"} {
		if got := Kind(name); got != "text" {
			t.Errorf("%s: kind %q, want text", name, got)
		}
	}
	if got := Kind(".unknownrc"); got != "" {
		t.Errorf(".unknownrc: kind %q", got)
	}
}
