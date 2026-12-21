package cli

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// resolveAllowedDir validates the --allowed-dir root and returns its real path.
func resolveAllowedDir(raw string) (string, error) {
	if strings.TrimSpace(raw) == "" {
		return "", nil
	}
	expanded, err := expandTilde(strings.TrimSpace(raw))
	if err != nil {
		return "", err
	}
	abs, err := filepath.Abs(expanded)
	if err != nil {
		return "", err
	}
	real, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return "", fmt.Errorf("allowed directory %q: %w", raw, err)
	}
	info, err := os.Stat(real)
	if err != nil {
		return "", fmt.Errorf("allowed directory %q: %w", raw, err)
	}
	if !info.IsDir() {
		return "", fmt.Errorf("allowed directory %q is not a directory", raw)
	}
	return real, nil
}

// confineToDir resolves target through any symlinks in its existing part and
// rejects it unless the result lies inside root (a real path from
// resolveAllowedDir). Like the reference filesystem MCP server, it checks the
// resolved path rather than the string the caller supplied, so a symlink
// inside root cannot point outside it. Components that do not exist yet cannot
// be symlinks, so they are appended unresolved.
func confineToDir(root, target string) (string, error) {
	resolved, err := resolveQueueDir(target)
	if err != nil {
		return "", err
	}
	return checkResolvedPath(root, resolved)
}

// Canonicalize the existing prefix without creating the destination. A queue
// records this path and rechecks it when the download is actually run.
func resolveQueueDir(target string) (string, error) {
	abs, err := filepath.Abs(target)
	if err != nil {
		return "", err
	}
	existing, rest := abs, ""
	for {
		_, err := os.Lstat(existing)
		if err == nil {
			break
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return "", err
		}
		parent := filepath.Dir(existing)
		if parent == existing {
			return "", fmt.Errorf("%s: no existing parent directory", target)
		}
		rest = filepath.Join(filepath.Base(existing), rest)
		existing = parent
	}
	real, err := filepath.EvalSymlinks(existing)
	if err != nil {
		// Fail closed: Windows reports paths through a junction as missing here.
		return "", fmt.Errorf("%s: cannot resolve the path for the allowed directory check: %w", target, err)
	}
	return filepath.Join(real, rest), nil
}

func checkResolvedPath(root, resolved string) (string, error) {
	rel, err := filepath.Rel(root, resolved)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return "", fmt.Errorf("%s is outside the allowed directory %s", resolved, root)
	}
	// EvalSymlinks does not follow Windows junctions (mount points); they
	// report ModeIrregular and could still lead outside root, so refuse them.
	dir := root
	for _, part := range strings.Split(rel, string(filepath.Separator)) {
		if part == "." || part == "" {
			continue
		}
		dir = filepath.Join(dir, part)
		info, err := os.Lstat(dir)
		if errors.Is(err, fs.ErrNotExist) {
			break
		}
		if err != nil {
			return "", err
		}
		if info.Mode()&fs.ModeIrregular != 0 {
			return "", fmt.Errorf("%s passes through %s, a junction or mount point the allowed directory check cannot follow", resolved, dir)
		}
	}
	return resolved, nil
}

// Pin both roots at server startup. The download folder need not exist yet;
// listing tools, even in read-only mode, must not create it.
func (o *mcpServerOptions) enableWorkspace() error {
	if o.AllowedDir != "" {
		return errors.New("--workspace cannot be combined with --allowed-dir")
	}
	wd, err := resolveAllowedDir(".")
	if err != nil {
		return err
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	if !filepath.IsAbs(home) {
		return errors.New("expected an absolute home directory")
	}
	root, err := resolveAllowedDir(home)
	if err != nil {
		return err
	}
	downloads, err := resolveQueueDir(filepath.Join(root, "Downloads"))
	if err != nil {
		return err
	}
	if info, err := os.Stat(downloads); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	} else if err == nil && !info.IsDir() {
		return errors.New("Downloads is not a directory")
	}
	if filepath.Dir(downloads) == downloads || downloads == root {
		return errors.New("Downloads must point to a dedicated directory")
	}
	o.Workspace, o.Downloads = wd, downloads
	return nil
}

func (o mcpServerOptions) confine(path string) (string, error) {
	if o.Workspace == "" {
		if o.AllowedDir == "" {
			return path, nil
		}
		return confineToDir(o.AllowedDir, path)
	}
	if !filepath.IsAbs(path) {
		path = filepath.Join(o.Workspace, path)
	}
	resolved, err := resolveQueueDir(path)
	if err != nil {
		return "", err
	}
	if _, err := checkResolvedPath(o.Downloads, resolved); err == nil {
		return resolved, nil
	}
	if filepath.Dir(o.Workspace) != o.Workspace {
		if _, err := checkResolvedPath(o.Workspace, resolved); err == nil {
			return resolved, nil
		}
	}
	return "", errors.New("path outside the allowed directory: use ~/Downloads or the current workspace")
}

func (o mcpServerOptions) workspaceDestination(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		raw = o.Downloads
	}
	path, err := expandTilde(raw)
	if err != nil {
		return "", err
	}
	return o.confine(path)
}
