package agentdoc

import (
	"os"
	"path/filepath"
)

// Bake fills dir as the sandbox image bakes
// /opt/opencode-home/.config/opencode: the plugins of the repository at
// root and the built-in tools' texts. When OPENCODE_BAKE names a baked
// home, its installed npm packages come along, so opencode skips its
// install of about a minute at start. The packages are pinned by
// opencode's version, not by the commit, so a baked home of another
// commit serves.
func Bake(root, dir string) error {
	if from := os.Getenv("OPENCODE_BAKE"); from != "" {
		if err := os.CopyFS(dir, os.DirFS(from)); err != nil {
			return err
		}
		for _, d := range []string{"plugins", "tool-text"} {
			if err := os.RemoveAll(filepath.Join(dir, d)); err != nil {
				return err
			}
		}
	}
	if err := os.CopyFS(filepath.Join(dir, "plugins"), os.DirFS(filepath.Join(root, "opencode-plugin", "plugins"))); err != nil {
		return err
	}
	return os.CopyFS(filepath.Join(dir, "tool-text"), os.DirFS(filepath.Join(root, "internal", "prompts", "tools")))
}
