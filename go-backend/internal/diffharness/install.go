package diffharness

// A deterministic install tree for the harness.
//
// The frontend bundles (static/js, static/css) are produced by gulp and are not
// part of the repository, so the real checkout serves them only after a build.
// The harness therefore runs the Go backend against a temporary install tree
// that holds the committed templates/localization/themes plus fixed placeholder
// bundles. That makes the index page and the static asset responses identical on
// every machine, which is what a recorded fixture needs.

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
)

// HarnessVersion is the APP_VERSION the harness exercises (SNAPPYMAIL_DEV).
const HarnessVersion = "0.0.0"

// harnessAssets are the placeholder files of the built frontend bundles.
var harnessAssets = map[string]string{
	"static/css/boot.min.css":    "/* boot */\n",
	"static/css/app.min.css":     "/* app */\n",
	"static/css/admin.min.css":   "/* admin */\n",
	"static/js/min/boot.min.js":  "// boot\n",
	"static/js/min/libs.min.js":  "// libs\n",
	"static/js/min/app.min.js":   "// app\n",
	"static/favicon.png":         "png",
	"static/manifest.json":       "{}\n",
	"static/sounds/new-mail.mp3": "mp3",
}

// harnessDirectories are the committed version-root folders the responses read.
var harnessDirectories = []string{
	"app/localization",
	"app/templates",
	"themes",
}

// PrepareInstallTree builds a temporary install tree below a fresh temp folder.
// The returned cleanup removes it.
func PrepareInstallTree(repoRoot string) (string, func(), error) {
	source := filepath.Join(repoRoot, "snappymail", "v", HarnessVersion)

	root, err := os.MkdirTemp("", "snappymail-diff-tree-*")
	if nil != err {
		return "", nil, fmt.Errorf("create install tree: %w", err)
	}

	cleanup := func() {
		_ = os.RemoveAll(root)
	}

	versionRoot := filepath.Join(root, "snappymail", "v", HarnessVersion)

	for _, relative := range harnessDirectories {
		if err := copyTree(
			filepath.Join(source, filepath.FromSlash(relative)),
			filepath.Join(versionRoot, filepath.FromSlash(relative)),
		); nil != err {
			cleanup()
			return "", nil, fmt.Errorf("copy %s: %w", relative, err)
		}
	}

	for relative, content := range harnessAssets {
		name := filepath.Join(versionRoot, filepath.FromSlash(relative))
		if err := os.MkdirAll(filepath.Dir(name), 0o755); nil != err {
			cleanup()
			return "", nil, fmt.Errorf("create %s: %w", relative, err)
		}
		if err := os.WriteFile(name, []byte(content), 0o644); nil != err {
			cleanup()
			return "", nil, fmt.Errorf("write %s: %w", relative, err)
		}
	}

	return root, cleanup, nil
}

// copyTree copies a directory recursively.
func copyTree(source, target string) error {
	return filepath.WalkDir(source, func(path string, entry fs.DirEntry, err error) error {
		if nil != err {
			return err
		}

		relative, err := filepath.Rel(source, path)
		if nil != err {
			return err
		}
		destination := filepath.Join(target, relative)

		if entry.IsDir() {
			return os.MkdirAll(destination, 0o755)
		}
		if !entry.Type().IsRegular() {
			return nil
		}

		content, err := os.ReadFile(path)
		if nil != err {
			return err
		}

		return os.WriteFile(destination, content, 0o644)
	})
}
