package agent

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// inWorkspace resolves path against the workspace and returns it only when it
// stays inside the workspace. Relative paths are taken from the workspace;
// absolute paths and "~/" are accepted only when they point into it. Symbolic
// links are followed, so a link inside the workspace cannot lead out of it.
func inWorkspace(workspace, path string) (string, error) {
	root, err := filepath.Abs(workspace)
	if err != nil {
		return "", err
	}
	path = strings.TrimSpace(path)
	if path == "" {
		return root, nil
	}
	if path == "~" || strings.HasPrefix(path, "~/") {
		if home, err := os.UserHomeDir(); err == nil {
			path = filepath.Join(home, strings.TrimPrefix(path, "~"))
		}
	}
	if !filepath.IsAbs(path) {
		path = filepath.Join(root, path)
	}
	path = filepath.Clean(path)

	realRoot, err := realPath(root)
	if err != nil {
		return "", err
	}
	real, err := realPath(path)
	if err != nil {
		return "", err
	}
	if !within(realRoot, real) {
		return "", &OutsideWorkspaceError{Path: path, Workspace: root}
	}
	return path, nil
}

// OutsideWorkspaceError is returned when a tool is asked to work on a path
// outside the workspace.
type OutsideWorkspaceError struct {
	Path      string
	Workspace string
}

func (e *OutsideWorkspaceError) Error() string {
	return e.Path + " is outside the workspace " + e.Workspace + "; only paths inside the workspace can be used"
}

// realPath follows the symbolic links of the longest part of path that
// exists, and keeps the rest (a file still to be created) as it is.
func realPath(path string) (string, error) {
	rest := ""
	for {
		real, err := filepath.EvalSymlinks(path)
		if err == nil {
			return filepath.Join(real, rest), nil
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return "", err
		}
		parent := filepath.Dir(path)
		if parent == path {
			return filepath.Join(path, rest), nil
		}
		rest = filepath.Join(filepath.Base(path), rest)
		path = parent
	}
}

func within(root, path string) bool {
	rel, err := filepath.Rel(root, path)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)
}
