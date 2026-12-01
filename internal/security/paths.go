package security

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"
)

// PathGuard enforces that managed commands only touch allowed repository roots.
type PathGuard struct{ roots []string }

// NewPathGuard resolves symlinks in the allowed roots. Roots that do not exist are skipped.
func NewPathGuard(roots []string) *PathGuard {
	g := &PathGuard{}
	for _, r := range roots {
		if r == "" {
			continue
		}
		abs, err := filepath.Abs(r)
		if err != nil {
			continue
		}
		if real, err := filepath.EvalSymlinks(abs); err == nil {
			abs = real
		}
		g.roots = append(g.roots, filepath.Clean(abs))
	}
	return g
}

// AddRoot allows another root (used for the managed worktree directory).
func (g *PathGuard) AddRoot(r string) {
	if abs, err := filepath.Abs(r); err == nil {
		if real, err := filepath.EvalSymlinks(abs); err == nil {
			abs = real
		}
		g.roots = append(g.roots, filepath.Clean(abs))
	}
}

// Roots returns the resolved allowed roots.
func (g *PathGuard) Roots() []string { return append([]string(nil), g.roots...) }

// Check resolves p (following symlinks) and returns it if it lies within an allowed root.
func (g *PathGuard) Check(p string) (string, error) {
	if strings.TrimSpace(p) == "" {
		return "", errors.New("path is empty")
	}
	if strings.ContainsRune(p, 0) {
		return "", errors.New("path contains a NUL byte")
	}
	if len(g.roots) == 0 {
		return "", errors.New("no repository roots are allowed: add workspace.allowed_repository_paths to the configuration")
	}
	abs, err := filepath.Abs(p)
	if err != nil {
		return "", err
	}
	real, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return "", fmt.Errorf("path %s does not exist", p)
	}
	real = filepath.Clean(real)
	for _, root := range g.roots {
		if real == root || strings.HasPrefix(real, root+string(filepath.Separator)) {
			return real, nil
		}
	}
	return "", fmt.Errorf("path %s is outside the allowed repository roots", p)
}
