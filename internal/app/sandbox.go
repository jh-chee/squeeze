package app

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

var errUnsafePath = errors.New("path is outside the configured media root")

// libraryKeySeparator joins the folder paths of a multi-folder library into
// the one key the store and the API use for it.
const libraryKeySeparator = "\n"

const maxLibraryFolders = 20

type sandboxFolder struct {
	// name is the first path segment of this folder's files in a multi-folder
	// library, and empty when the library is a single folder.
	name     string
	root     string
	realRoot string
}

type sandbox struct {
	// root is the library key: the folder path, or the sorted folder paths
	// joined by libraryKeySeparator.
	root    string
	folders []sandboxFolder
}

type LibraryRoot struct {
	Name string `json:"name"`
	Path string `json:"path"`
}

func libraryRoots(key string) []string {
	return strings.Split(key, libraryKeySeparator)
}

func newSandbox(key string) (*sandbox, error) {
	paths := libraryRoots(key)
	if len(paths) == 1 {
		folder, err := newSandboxFolder("", paths[0])
		if err != nil {
			return nil, err
		}
		return &sandbox{root: folder.root, folders: []sandboxFolder{folder}}, nil
	}
	unique := make(map[string]bool, len(paths))
	cleaned := make([]string, 0, len(paths))
	for _, path := range paths {
		path = filepath.Clean(path)
		if path == "." || unique[path] {
			continue
		}
		unique[path] = true
		cleaned = append(cleaned, path)
	}
	sort.Strings(cleaned)
	if len(cleaned) > maxLibraryFolders {
		return nil, fmt.Errorf("a library holds at most %d folders", maxLibraryFolders)
	}
	if len(cleaned) == 1 {
		return newSandbox(cleaned[0])
	}
	folders := make([]sandboxFolder, 0, len(cleaned))
	used := make(map[string]bool, len(cleaned))
	for _, path := range cleaned {
		name := folderLabel(path)
		for suffix := 2; used[strings.ToLower(name)]; suffix++ {
			name = folderLabel(path) + " (" + strconv.Itoa(suffix) + ")"
		}
		used[strings.ToLower(name)] = true
		folder, err := newSandboxFolder(name, path)
		if err != nil {
			return nil, err
		}
		for _, other := range folders {
			if pathWithin(other.realRoot, folder.realRoot) || pathWithin(folder.realRoot, other.realRoot) {
				return nil, fmt.Errorf("%s and %s overlap; add only the outer folder", other.root, folder.root)
			}
		}
		folders = append(folders, folder)
	}
	return &sandbox{root: strings.Join(cleaned, libraryKeySeparator), folders: folders}, nil
}

func newSandboxFolder(name, root string) (sandboxFolder, error) {
	if strings.Contains(root, libraryKeySeparator) {
		return sandboxFolder{}, errors.New("folder paths cannot contain a line break")
	}
	realRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		return sandboxFolder{}, fmt.Errorf("resolve media root symlinks: %w", err)
	}
	info, err := os.Stat(realRoot)
	if err != nil {
		return sandboxFolder{}, fmt.Errorf("open media root: %w", err)
	}
	if !info.IsDir() {
		return sandboxFolder{}, fmt.Errorf("media root is not a directory: %s", root)
	}
	return sandboxFolder{name: name, root: filepath.Clean(root), realRoot: filepath.Clean(realRoot)}, nil
}

// folderLabel names a folder by its last path element, or by its drive for a
// drive root such as /mnt/d or D:\.
func folderLabel(path string) string {
	name := filepath.Base(path)
	if volume := filepath.VolumeName(path); volume != "" && (name == volume || name == string(filepath.Separator)) {
		name = strings.TrimSuffix(volume, ":")
	}
	if name == "" || name == "." || name == string(filepath.Separator) {
		return "Media"
	}
	return name
}

// relative returns the library path of a path inside this folder.
func (f *sandboxFolder) relative(inside string) string {
	if f.name == "" {
		return inside
	}
	if inside == "." {
		return f.name
	}
	return f.name + "/" + inside
}

func (s *sandbox) multiFolder() bool {
	return len(s.folders) > 1
}

func (s *sandbox) name() string {
	if !s.multiFolder() {
		return filepath.Base(s.root)
	}
	names := make([]string, len(s.folders))
	for index, folder := range s.folders {
		names[index] = folder.name
	}
	return strings.Join(names, " + ")
}

func (s *sandbox) roots() []LibraryRoot {
	roots := make([]LibraryRoot, len(s.folders))
	for index, folder := range s.folders {
		roots[index] = LibraryRoot{Name: folder.name, Path: folder.root}
	}
	if !s.multiFolder() {
		roots[0].Name = filepath.Base(s.root)
	}
	return roots
}

// isLibraryRoot reports whether a path names the virtual top of a
// multi-folder library, which has no directory of its own.
func (s *sandbox) isLibraryRoot(relative string) bool {
	return s.multiFolder() && (relative == "" || filepath.Clean(filepath.FromSlash(relative)) == ".")
}

// split cleans a library path and returns its folder and the native path
// inside that folder.
func (s *sandbox) split(relative string) (*sandboxFolder, string, error) {
	if relative == "" {
		relative = "."
	}
	native := filepath.FromSlash(relative)
	if filepath.IsAbs(native) || filepath.VolumeName(native) != "" {
		return nil, "", errUnsafePath
	}
	clean := filepath.Clean(native)
	if clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) {
		return nil, "", errUnsafePath
	}
	if !s.multiFolder() {
		return &s.folders[0], clean, nil
	}
	first, inside, _ := strings.Cut(clean, string(filepath.Separator))
	if inside == "" {
		inside = "."
	}
	for index := range s.folders {
		if s.folders[index].name == first {
			return &s.folders[index], inside, nil
		}
	}
	return nil, "", errUnsafePath
}

func (s *sandbox) resolve(relative string) (string, string, error) {
	folder, inside, err := s.split(relative)
	if err != nil {
		return "", "", err
	}
	candidate := filepath.Join(folder.root, inside)
	real, err := filepath.EvalSymlinks(candidate)
	if err != nil {
		return "", "", err
	}
	if !pathWithin(folder.realRoot, real) {
		return "", "", errUnsafePath
	}
	rel, err := filepath.Rel(folder.root, candidate)
	if err != nil {
		return "", "", err
	}
	return candidate, folder.relative(filepath.ToSlash(rel)), nil
}

func (s *sandbox) outputPath(relative string) (string, string, error) {
	folder, inside, err := s.split(relative)
	if err != nil {
		return "", "", err
	}
	if inside == "." {
		return "", "", errUnsafePath
	}
	parent := filepath.Dir(inside)
	resolvedParent, _, err := s.resolve(folder.relative(filepath.ToSlash(parent)))
	if err != nil {
		return "", "", err
	}
	candidate := filepath.Join(resolvedParent, filepath.Base(inside))
	if !pathWithin(folder.root, candidate) {
		return "", "", errUnsafePath
	}
	return candidate, folder.relative(filepath.ToSlash(inside)), nil
}

// absolute returns the real file system path of a file in this library,
// without requiring the file to exist.
func (s *sandbox) absolute(relative string) (string, bool) {
	folder, inside, err := s.split(relative)
	if err != nil || inside == "." {
		return "", false
	}
	return filepath.Join(folder.realRoot, inside), true
}

// libraryPath returns the path in this library of a real file system path,
// or false when the path is outside every folder of the library.
func (s *sandbox) libraryPath(absolute string) (string, bool) {
	for index := range s.folders {
		folder := &s.folders[index]
		rel, err := filepath.Rel(folder.realRoot, absolute)
		if err == nil && rel != "." && pathWithin(folder.realRoot, absolute) {
			return folder.relative(filepath.ToSlash(rel)), true
		}
	}
	return "", false
}

// convertLibraryPath turns a path saved under another library into the path
// of the same file in this library.
func (s *sandbox) convertLibraryPath(from *sandbox, relative string) (string, bool) {
	absolute, ok := from.absolute(relative)
	if !ok {
		return "", false
	}
	return s.libraryPath(absolute)
}

// savedLibraries opens the libraries that records were saved under, once per
// key, starting from the current one. It returns nil for a key whose folders
// no longer open.
func savedLibraries(current *sandbox) func(key string) *sandbox {
	opened := map[string]*sandbox{current.root: current}
	return func(key string) *sandbox {
		library, ok := opened[key]
		if !ok {
			library, _ = newSandbox(key)
			opened[key] = library
		}
		return library
	}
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
