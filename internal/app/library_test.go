package app

import (
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestMultiFolderSandbox(t *testing.T) {
	base := t.TempDir()
	first := filepath.Join(base, "a", "Videos")
	second := filepath.Join(base, "b", "Videos")
	for _, dir := range []string{filepath.Join(first, "trip"), second} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(first, "trip", "clip.mp4"), []byte("fixture"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(second, "clip.mp4"), []byte("fixture"), 0o644); err != nil {
		t.Fatal(err)
	}

	fs, err := newSandbox(second + libraryKeySeparator + first + libraryKeySeparator + first)
	if err != nil {
		t.Fatal(err)
	}
	if fs.root != first+libraryKeySeparator+second {
		t.Fatalf("library key is not sorted and deduplicated: %q", fs.root)
	}
	if got := fs.roots(); len(got) != 2 || got[0] != (LibraryRoot{Name: "Videos", Path: first}) || got[1] != (LibraryRoot{Name: "Videos (2)", Path: second}) {
		t.Fatalf("unexpected folder names: %#v", got)
	}
	if !fs.isLibraryRoot(".") || !fs.isLibraryRoot("") || fs.isLibraryRoot("Videos") {
		t.Fatal("library root detection is wrong")
	}

	abs, clean, err := fs.resolve("Videos/trip/clip.mp4")
	if err != nil || abs != filepath.Join(first, "trip", "clip.mp4") || clean != "Videos/trip/clip.mp4" {
		t.Fatalf("first folder path: abs=%q clean=%q err=%v", abs, clean, err)
	}
	abs, clean, err = fs.resolve("Videos (2)/clip.mp4")
	if err != nil || abs != filepath.Join(second, "clip.mp4") || clean != "Videos (2)/clip.mp4" {
		t.Fatalf("second folder path: abs=%q clean=%q err=%v", abs, clean, err)
	}
	if _, clean, err := fs.resolve("Videos"); err != nil || clean != "Videos" {
		t.Fatalf("folder top: clean=%q err=%v", clean, err)
	}
	for _, unsafe := range []string{".", "clip.mp4", "Other/clip.mp4", "../clip.mp4", "/etc/passwd", "Videos/../../clip.mp4", "Videos/../../../a/Videos/trip/clip.mp4"} {
		if _, _, err := fs.resolve(unsafe); err == nil {
			t.Errorf("expected %q to be rejected", unsafe)
		}
	}
	if output, clean, err := fs.outputPath("Videos (2)/clip_squeezed.mp4"); err != nil || output != filepath.Join(second, "clip_squeezed.mp4") || clean != "Videos (2)/clip_squeezed.mp4" {
		t.Fatalf("output path: output=%q clean=%q err=%v", output, clean, err)
	}
	for _, unsafe := range []string{"out.mp4", "Videos", "Other/out.mp4"} {
		if _, _, err := fs.outputPath(unsafe); err == nil {
			t.Errorf("expected output %q to be rejected", unsafe)
		}
	}
	if runtime.GOOS != "windows" {
		if err := os.Symlink(first, filepath.Join(second, "escape")); err != nil {
			t.Fatal(err)
		}
		if _, _, err := fs.resolve("Videos (2)/escape/trip/clip.mp4"); err == nil {
			t.Error("expected a symlink into another library folder to be rejected")
		}
	}

	if _, err := newSandbox(first + libraryKeySeparator + filepath.Join(first, "trip")); err == nil || !strings.Contains(err.Error(), "overlap") {
		t.Fatalf("nested folders were accepted: %v", err)
	}
	if _, err := newSandbox(first + libraryKeySeparator + filepath.Join(first, "trip", "clip.mp4")); err == nil {
		t.Fatal("a file was accepted as a library folder")
	}
	single, err := newSandbox(first + libraryKeySeparator + first)
	if err != nil || single.multiFolder() || single.root != first {
		t.Fatalf("a repeated folder did not collapse to a single-folder library: %#v %v", single, err)
	}
	if _, clean, err := single.resolve("trip/clip.mp4"); err != nil || clean != "trip/clip.mp4" {
		t.Fatalf("single-folder paths changed: clean=%q err=%v", clean, err)
	}
}

func TestMultiFolderLibraryAPI(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not installed")
	}
	if _, err := exec.LookPath("ffprobe"); err != nil {
		t.Skip("ffprobe not installed")
	}
	base := t.TempDir()
	phone := filepath.Join(base, "Phone")
	camera := filepath.Join(base, "Camera")
	for _, dir := range []string{phone, filepath.Join(camera, "2024")} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	phoneClip := filepath.Join(phone, "phone.mp4")
	generate := exec.Command(
		"ffmpeg", "-hide_banner", "-loglevel", "error",
		"-f", "lavfi", "-i", "testsrc2=size=320x180:rate=24",
		"-t", "1", "-c:v", "libx264", "-preset", "ultrafast", "-y", phoneClip,
	)
	if output, err := generate.CombinedOutput(); err != nil {
		t.Fatalf("generate fixture: %v\n%s", err, output)
	}
	fixture, err := os.ReadFile(phoneClip)
	if err != nil {
		t.Fatal(err)
	}
	cameraClip := filepath.Join(camera, "2024", "camera.mp4")
	if err := os.WriteFile(cameraClip, fixture, 0o644); err != nil {
		t.Fatal(err)
	}

	dataDir := t.TempDir()
	server, err := NewWithOptions("", Options{DataDir: dataDir})
	if err != nil {
		t.Fatal(err)
	}
	handler := server.Routes()
	var health struct {
		Root     string        `json:"root"`
		RootName string        `json:"rootName"`
		Roots    []LibraryRoot `json:"roots"`
	}
	postJSON(t, handler, "/api/root", map[string]any{"paths": []string{phone, camera}}, http.StatusOK, &health)
	if health.RootName != "Camera + Phone" || len(health.Roots) != 2 || health.Roots[0].Path != camera {
		t.Fatalf("unexpected multi-folder health: %#v", health)
	}
	postJSON(t, handler, "/api/root", map[string]any{"paths": []string{phone, base}}, http.StatusBadRequest, nil)

	var folders struct {
		Folders []Folder `json:"folders"`
	}
	getJSON(t, handler, "/api/folders?path=.", &folders)
	if len(folders.Folders) != 2 || folders.Folders[0].Path != "Camera" || folders.Folders[1].Path != "Phone" {
		t.Fatalf("library top did not list its folders: %#v", folders)
	}
	getJSON(t, handler, "/api/folders?path=Camera", &folders)
	if len(folders.Folders) != 1 || folders.Folders[0].Path != "Camera/2024" {
		t.Fatalf("folder listing inside a library folder: %#v", folders)
	}

	var scan ScanResult
	postJSON(t, handler, "/api/scan", map[string]any{"path": ".", "recursive": true}, http.StatusOK, &scan)
	if len(scan.Videos) != 2 || scan.Videos[0].Path != "Camera/2024/camera.mp4" || scan.Videos[0].Directory != "Camera/2024" || scan.Videos[1].Path != "Phone/phone.mp4" {
		t.Fatalf("unexpected multi-folder scan: %#v", scan.Videos)
	}
	postJSON(t, handler, "/api/scan", map[string]any{"path": "Phone", "recursive": true}, http.StatusOK, &scan)
	if len(scan.Videos) != 1 || scan.Videos[0].Path != "Phone/phone.mp4" || scan.Reused != 1 {
		t.Fatalf("scan of one library folder: %#v", scan)
	}

	settings := CompressionSettings{
		CRF: 30, VideoEncoder: "libx264", Preset: "ultrafast", Audio: "aac", AudioBitrate: 96,
		Container: "mp4", Postfix: "_squeezed", Mode: "parallel", Parallelism: 2,
	}
	var accepted Job
	postJSON(t, handler, "/api/jobs", JobRequest{Paths: []string{"Camera/2024/camera.mp4", "Phone/phone.mp4"}, Settings: settings}, http.StatusAccepted, &accepted)
	var finished Job
	for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline); time.Sleep(100 * time.Millisecond) {
		getJSON(t, handler, "/api/jobs/"+accepted.ID, &finished)
		if finished.Status == "completed" || finished.Status == "completed_with_errors" {
			break
		}
	}
	if finished.Status != "completed" {
		t.Fatalf("job did not complete: %#v", finished)
	}
	if _, err := os.Stat(filepath.Join(phone, "phone_squeezed.mp4")); err != nil {
		t.Fatalf("output was not written next to its input: %v", err)
	}

	var approved Task
	for _, task := range finished.Tasks {
		if task.InputPath == "Phone/phone.mp4" {
			postJSON(t, handler, "/api/reviews/delete-original", map[string]any{
				"jobId": accepted.ID, "taskId": task.ID, "confirm": true,
			}, http.StatusOK, &approved)
		}
	}
	if !strings.HasPrefix(approved.RecycledPath, "Phone/"+squeezeTrashDirectory+"/files/") {
		t.Fatalf("original did not go to its own folder's recovery folder: %q", approved.RecycledPath)
	}
	if _, err := os.Stat(phoneClip); !os.IsNotExist(err) {
		t.Fatalf("original still exists: %v", err)
	}
	postJSON(t, handler, "/api/reviews/undo", map[string]any{"jobId": accepted.ID, "taskId": approved.ID}, http.StatusOK, &approved)
	if _, err := os.Stat(phoneClip); err != nil {
		t.Fatalf("undo did not restore the original: %v", err)
	}
	postJSON(t, handler, "/api/reviews/delete-original", map[string]any{
		"jobId": accepted.ID, "taskId": approved.ID, "confirm": true,
	}, http.StatusOK, &approved)
	for _, task := range finished.Tasks {
		if task.ID != approved.ID {
			postJSON(t, handler, "/api/reviews/keep-both", map[string]any{"jobId": accepted.ID, "taskId": task.ID}, http.StatusOK, nil)
		}
	}
	var emptied RecoveryCleanupResult
	deleteJSONResponse(t, handler, "/api/recovery", http.StatusOK, &emptied)
	if emptied.Removed != 1 {
		t.Fatalf("recovery folder was not emptied: %#v", emptied)
	}
	if _, err := os.Stat(filepath.Join(phone, squeezeTrashDirectory)); !os.IsNotExist(err) {
		t.Fatalf("empty recovery folder was left behind: %v", err)
	}

	var recent struct {
		Folders []RecentFolder `json:"folders"`
	}
	getJSON(t, handler, "/api/recent-folders", &recent)
	if len(recent.Folders) != 1 || !recent.Folders[0].Active || len(recent.Folders[0].Paths) != 2 || recent.Folders[0].Name != "Camera + Phone" {
		t.Fatalf("unexpected recent libraries: %#v", recent.Folders)
	}
	if err := server.Close(); err != nil {
		t.Fatal(err)
	}

	restarted, err := NewWithOptions("", Options{DataDir: dataDir})
	if err != nil {
		t.Fatal(err)
	}
	defer restarted.Close()
	if restarted.Root() != camera+libraryKeySeparator+phone {
		t.Fatalf("restart restored %q", restarted.Root())
	}
	var jobs struct {
		Jobs []Job `json:"jobs"`
	}
	getJSON(t, restarted.Routes(), "/api/jobs", &jobs)
	if len(jobs.Jobs) != 1 {
		t.Fatalf("multi-folder job history was not restored: %#v", jobs)
	}
}
