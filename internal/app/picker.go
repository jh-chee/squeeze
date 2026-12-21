package app

import (
	"context"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
	"unicode/utf16"
)

var errPickerCancelled = errors.New("folder selection cancelled")
var errRootLocked = errors.New("the media root cannot be changed after jobs have been created; restart Squeeze to choose another root")

// handlePickFolder opens the system folder picker. With ?add=1 the picked
// folder joins the current library instead of replacing it.
func (s *Server) handlePickFolder(w http.ResponseWriter, r *http.Request) {
	selected, err := pickFolder()
	if errors.Is(err, errPickerCancelled) {
		writeJSON(w, http.StatusOK, map[string]any{"cancelled": true})
		return
	}
	if err != nil {
		writeAPIError(w, http.StatusServiceUnavailable, err)
		return
	}
	if fs, _ := s.current(); fs != nil && r.URL.Query().Get("add") == "1" {
		selected = fs.root + libraryKeySeparator + selected
	}
	if err := s.configureRoot(selected); errors.Is(err, errRootLocked) {
		writeAPIError(w, http.StatusConflict, err)
		return
	} else if err != nil {
		writeAPIError(w, http.StatusBadRequest, err)
		return
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	writeJSON(w, http.StatusOK, s.healthPayload())
}

func (s *Server) handleSetRoot(w http.ResponseWriter, r *http.Request) {
	var request struct {
		Path  string   `json:"path"`
		Paths []string `json:"paths"`
	}
	if err := decodeJSON(w, r, &request); err != nil {
		writeAPIError(w, http.StatusBadRequest, err)
		return
	}
	paths := request.Paths
	if len(paths) == 0 {
		paths = []string{request.Path}
	}
	for index, path := range paths {
		normalized, err := normalizeEnteredRoot(path)
		if err != nil {
			writeAPIError(w, http.StatusBadRequest, err)
			return
		}
		paths[index] = normalized
	}
	selected := strings.Join(paths, libraryKeySeparator)
	if err := s.configureRoot(selected); errors.Is(err, errRootLocked) {
		writeAPIError(w, http.StatusConflict, err)
		return
	} else if err != nil {
		writeAPIError(w, http.StatusBadRequest, err)
		return
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	writeJSON(w, http.StatusOK, s.healthPayload())
}

func (s *Server) configureRoot(selected string) error {
	fs, err := newSandbox(selected)
	if err != nil {
		return err
	}
	// Serialize root changes on their own lock so the slow parts (stopping the
	// previous queue, reloading jobs) never hold the request lock.
	s.rootChange.Lock()
	defer s.rootChange.Unlock()

	previous, _ := s.currentJobs()
	if previous != nil {
		if previous.hasActive() {
			return errRootLocked
		}
		// The outgoing manager owns runner goroutines and possibly an FFmpeg
		// process that is still winding down. Stop it before replacing it so
		// it cannot keep writing to the library behind the new root.
		if err := previous.shutdown(); err != nil {
			return fmt.Errorf("stop the previous media folder's queue: %w", err)
		}
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	displayPath := selected
	if fs.multiFolder() {
		displayPath = fs.root
	}
	recent, err := s.store.touchFolder(ctx, fs.root, displayPath, fs.name())
	cancel()
	if err != nil {
		return err
	}
	jobs, err := newJobManager(fs, s.encoderByID, s.store)
	if err != nil {
		return err
	}
	s.mu.Lock()
	s.fs = fs
	s.jobs = jobs
	s.activeFolder = recent
	s.mu.Unlock()
	return nil
}

func normalizeEnteredRoot(raw string) (string, error) {
	selected := strings.TrimSpace(raw)
	if selected == "" {
		return "", errors.New("enter a folder path")
	}
	if runtime.GOOS == "linux" && isWSL() && looksLikeWindowsPath(selected) {
		return windowsPathToWSL(selected)
	}
	if selected == "~" || strings.HasPrefix(selected, "~/") {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", fmt.Errorf("resolve home directory: %w", err)
		}
		selected = filepath.Join(home, strings.TrimPrefix(selected, "~/"))
	}
	if !filepath.IsAbs(selected) {
		return "", errors.New("enter an absolute folder path")
	}
	return filepath.Clean(selected), nil
}

func pickFolder() (string, error) {
	command, err := folderPickerCommand()
	if err != nil {
		return "", err
	}
	output, err := command.Output()
	if err != nil {
		var message string
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			message = strings.TrimSpace(string(exitErr.Stderr))
		}
		if message == "" || strings.Contains(strings.ToLower(message), "cancel") {
			return "", errPickerCancelled
		}
		return "", fmt.Errorf("folder picker failed: %s", message)
	}
	selected := strings.TrimSpace(string(output))
	if selected == "" {
		return "", errPickerCancelled
	}
	if runtime.GOOS == "linux" && isWSL() {
		selected, err = windowsPathToWSL(selected)
		if err != nil {
			return "", err
		}
	}
	absolute, err := filepath.Abs(filepath.Clean(selected))
	if err != nil {
		return "", fmt.Errorf("resolve selected folder: %w", err)
	}
	info, err := os.Stat(absolute)
	if err != nil {
		return "", fmt.Errorf("open selected folder: %w", err)
	}
	if !info.IsDir() {
		return "", errors.New("the selected path is not a directory")
	}
	return absolute, nil
}

func folderPickerCommand() (*exec.Cmd, error) {
	switch runtime.GOOS {
	case "windows":
		return windowsFolderPicker("powershell.exe"), nil
	case "darwin":
		return exec.Command("osascript", "-e", `POSIX path of (choose folder with prompt "Choose a media folder for Squeeze")`), nil
	default:
		if isWSL() {
			powerShell, err := exec.LookPath("powershell.exe")
			if err != nil {
				return nil, errors.New("WSL was detected but powershell.exe was not found on PATH; enable Windows PATH integration for WSL")
			}
			return windowsFolderPicker(powerShell), nil
		}
		if path, err := exec.LookPath("zenity"); err == nil {
			return exec.Command(path, "--file-selection", "--directory", "--title=Choose a media folder for Squeeze"), nil
		}
		if path, err := exec.LookPath("kdialog"); err == nil {
			return exec.Command(path, "--getexistingdirectory", ".", "--title", "Choose a media folder for Squeeze"), nil
		}
		if path, err := exec.LookPath("yad"); err == nil {
			return exec.Command(path, "--file-selection", "--directory", "--title=Choose a media folder for Squeeze"), nil
		}
		return nil, errors.New("no graphical folder picker was found; install Zenity or KDialog, or start Squeeze with -root /path/to/videos")
	}
}

// windowsFolderPickerScript opens the Explorer-style "Select Folder" dialog
// (IFileOpenDialog with FOS_PICKFOLDERS) instead of the old BrowseForFolder tree.
const windowsFolderPickerScript = `$ProgressPreference = 'SilentlyContinue'
[Console]::OutputEncoding = [Text.Encoding]::UTF8
Add-Type -TypeDefinition @'
using System;
using System.Runtime.InteropServices;
public static class SqueezeFolderPicker {
  [ComImport, Guid("DC1C5A9C-E88A-4dde-A5A1-60F82A20AEF7")] class FileOpenDialog {}
  [ComImport, Guid("42f85136-db7e-439c-85f1-e4075d135fc8"), InterfaceType(ComInterfaceType.InterfaceIsIUnknown)]
  interface IFileDialog {
    [PreserveSig] int Show(IntPtr owner);
    void SetFileTypes(); void SetFileTypeIndex(); void GetFileTypeIndex(); void Advise(); void Unadvise();
    void SetOptions(uint options);
    void GetOptions(out uint options);
    void SetDefaultFolder(); void SetFolder(); void GetFolder(); void GetCurrentSelection(); void SetFileName(); void GetFileName();
    void SetTitle([MarshalAs(UnmanagedType.LPWStr)] string title);
    void SetOkButtonLabel(); void SetFileNameLabel();
    void GetResult(out IShellItem item);
  }
  [ComImport, Guid("43826D1E-E718-42EE-BC55-A1E261C37BFE"), InterfaceType(ComInterfaceType.InterfaceIsIUnknown)]
  interface IShellItem {
    void BindToHandler(); void GetParent();
    void GetDisplayName(uint sigdn, [MarshalAs(UnmanagedType.LPWStr)] out string name);
  }
  public static string Pick(string title) {
    var dialog = (IFileDialog)new FileOpenDialog();
    uint options;
    dialog.GetOptions(out options);
    dialog.SetOptions(options | 0x20 | 0x40);
    dialog.SetTitle(title);
    if (dialog.Show(IntPtr.Zero) != 0) return null;
    IShellItem item;
    dialog.GetResult(out item);
    string path;
    item.GetDisplayName(0x80058000, out path);
    return path;
  }
}
'@
$path = [SqueezeFolderPicker]::Pick('Choose a media folder for Squeeze')
if ($path) { [Console]::Write($path) } else { exit 1 }
`

func windowsFolderPicker(powerShell string) *exec.Cmd {
	return exec.Command(powerShell, "-NoProfile", "-STA", "-EncodedCommand", encodePowerShell(windowsFolderPickerScript))
}

// encodePowerShell returns the base64 UTF-16LE form -EncodedCommand expects,
// so the script reaches PowerShell without command-line quoting.
func encodePowerShell(script string) string {
	units := utf16.Encode([]rune(script))
	raw := make([]byte, 2*len(units))
	for i, unit := range units {
		binary.LittleEndian.PutUint16(raw[2*i:], unit)
	}
	return base64.StdEncoding.EncodeToString(raw)
}

func isWSL() bool {
	if os.Getenv("WSL_INTEROP") != "" || os.Getenv("WSL_DISTRO_NAME") != "" {
		return true
	}
	release, err := os.ReadFile("/proc/sys/kernel/osrelease")
	return err == nil && looksLikeWSL(string(release))
}

func looksLikeWSL(release string) bool {
	release = strings.ToLower(release)
	return strings.Contains(release, "microsoft") || strings.Contains(release, "wsl")
}

func looksLikeWindowsPath(path string) bool {
	if strings.HasPrefix(path, `\\`) {
		return true
	}
	return len(path) >= 3 &&
		((path[0] >= 'A' && path[0] <= 'Z') || (path[0] >= 'a' && path[0] <= 'z')) &&
		path[1] == ':' &&
		(path[2] == '\\' || path[2] == '/')
}

func windowsPathToWSL(windowsPath string) (string, error) {
	wslpath, err := exec.LookPath("wslpath")
	if err != nil {
		return "", errors.New("WSL folder selection succeeded, but wslpath was not found")
	}
	output, err := exec.Command(wslpath, "-u", windowsPath).CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("convert selected Windows path for WSL: %s", strings.TrimSpace(string(output)))
	}
	converted := strings.TrimSpace(string(output))
	if converted == "" {
		return "", errors.New("wslpath returned an empty path")
	}
	return converted, nil
}
