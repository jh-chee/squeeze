package app

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

var errUnsafePath = errors.New("path is outside the configured media root")

type sandbox struct {
	root     string
	realRoot string
}

func newSandbox(root string) (*sandbox, error) {
	realRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		return nil, fmt.Errorf("resolve media root symlinks: %w", err)
	}
	return &sandbox{root: filepath.Clean(root), realRoot: filepath.Clean(realRoot)}, nil
}

func (s *sandbox) resolve(relative string) (string, string, error) {
	if relative == "" {
		relative = "."
	}
	native := filepath.FromSlash(relative)
	if filepath.IsAbs(native) {
		return "", "", errUnsafePath
	}
	clean := filepath.Clean(native)
	if clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) {
		return "", "", errUnsafePath
	}

	candidate := filepath.Join(s.root, clean)
	real, err := filepath.EvalSymlinks(candidate)
	if err != nil {
		return "", "", err
	}
	if !pathWithin(s.realRoot, real) {
		return "", "", errUnsafePath
	}
	rel, err := filepath.Rel(s.root, candidate)
	if err != nil {
		return "", "", err
	}
	return candidate, filepath.ToSlash(rel), nil
}

func (s *sandbox) outputPath(relative string) (string, string, error) {
	native := filepath.FromSlash(relative)
	if filepath.IsAbs(native) {
		return "", "", errUnsafePath
	}
	clean := filepath.Clean(native)
	if clean == "." || clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) {
		return "", "", errUnsafePath
	}
	parent := filepath.Dir(clean)
	resolvedParent, _, err := s.resolve(filepath.ToSlash(parent))
	if err != nil {
		return "", "", err
	}
	candidate := filepath.Join(resolvedParent, filepath.Base(clean))
	if !pathWithin(s.root, candidate) {
		return "", "", errUnsafePath
	}
	return candidate, filepath.ToSlash(clean), nil
}

func pathWithin(root, target string) bool {
	rel, err := filepath.Rel(root, target)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func (s *sandbox) isRegular(relative string) (string, os.FileInfo, error) {
	abs, _, err := s.resolve(relative)
	if err != nil {
		return "", nil, err
	}
	info, err := os.Stat(abs)
	if err != nil {
		return "", nil, err
	}
	if !info.Mode().IsRegular() {
		return "", nil, fmt.Errorf("%q is not a regular file", relative)
	}
	return abs, info, nil
}
