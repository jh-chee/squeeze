package app

import (
	"context"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestConvertLibraryPath(t *testing.T) {
	base := t.TempDir()
	first := filepath.Join(base, "A")
	second := filepath.Join(base, "B")
	for _, dir := range []string{filepath.Join(first, "sub"), second} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	open := func(key string) *sandbox {
		t.Helper()
		fs, err := newSandbox(key)
		if err != nil {
			t.Fatal(err)
		}
		return fs
	}
	single := open(first)
	both := open(first + libraryKeySeparator + second)
	nested := open(filepath.Join(first, "sub"))

	for _, test := range []struct {
		name     string
		from, to *sandbox
		path     string
		want     string
		ok       bool
	}{
		{"single to multi", single, both, "x.mp4", "A/x.mp4", true},
		{"multi to single", both, single, "A/sub/x.mp4", "sub/x.mp4", true},
		{"outside the target", both, single, "B/y.mp4", "", false},
		{"into a subfolder library", single, nested, "sub/v.mp4", "v.mp4", true},
		{"recovery folder", single, both, ".squeeze-trash/files/1-x.mp4", "A/.squeeze-trash/files/1-x.mp4", true},
		{"library top", single, both, ".", "", false},
		{"escape", single, both, "../B/y.mp4", "", false},
		{"unknown folder", both, single, "C/x.mp4", "", false},
	} {
		got, ok := test.to.convertLibraryPath(test.from, test.path)
		if got != test.want || ok != test.ok {
			t.Errorf("%s: got %q, %v; want %q, %v", test.name, got, ok, test.want, test.ok)
		}
	}
	if absolute, ok := both.absolute("B/y.mp4"); !ok || absolute != filepath.Join(second, "y.mp4") {
		t.Errorf("absolute path: %q, %v", absolute, ok)
	}
	if path, ok := both.libraryPath(filepath.Join(second, "y.mp4")); !ok || path != "B/y.mp4" {
		t.Errorf("library path: %q, %v", path, ok)
	}
}

// Adding a folder to a library makes a new library key. The job history, the
// review actions and the "got bigger" marks must follow the files.
func TestHistoryFollowsFilesAcrossLibraries(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not installed")
	}
	base := t.TempDir()
	first := filepath.Join(base, "A")
	second := filepath.Join(base, "B")
	gone := filepath.Join(base, "C")
	for _, dir := range []string{first, second, gone} {
		if err := os.Mkdir(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"x.mp4", "y.mp4"} {
		generate := exec.Command(
			"ffmpeg", "-hide_banner", "-loglevel", "error",
			"-f", "lavfi", "-i", "testsrc2=size=160x120:rate=10",
			"-t", "1", "-c:v", "libx264", "-preset", "ultrafast", "-y", filepath.Join(first, name),
		)
		if output, err := generate.CombinedOutput(); err != nil {
			t.Fatalf("generate fixture: %v\n%s", err, output)
		}
	}
	compressed := []byte("compressed")
	if err := os.WriteFile(filepath.Join(first, "x_squeezed.mp4"), compressed, 0o644); err != nil {
		t.Fatal(err)
	}
	inputInfo, err := os.Stat(filepath.Join(first, "x.mp4"))
	if err != nil {
		t.Fatal(err)
	}

	server, err := NewWithOptions("", Options{DataDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()
	handler := server.Routes()
	ctx := context.Background()
	scan := func() map[string]Video {
		t.Helper()
		var result ScanResult
		postJSON(t, handler, "/api/scan", map[string]any{"path": ".", "recursive": true}, http.StatusOK, &result)
		videos := make(map[string]Video, len(result.Videos))
		for _, video := range result.Videos {
			videos[video.Path] = video
		}
		return videos
	}
	setRoot := func(paths ...string) {
		t.Helper()
		postJSON(t, handler, "/api/root", map[string]any{"paths": paths}, http.StatusOK, nil)
	}
	listJob := func(id string) (Job, bool) {
		t.Helper()
		var payload struct {
			Jobs []Job `json:"jobs"`
		}
		getJSON(t, handler, "/api/jobs", &payload)
		for _, job := range payload.Jobs {
			if job.ID == id {
				return job, true
			}
		}
		return Job{}, false
	}

	setRoot(first)
	scan()
	if err := server.store.markOutputGrew(ctx, first, "y.mp4", "libx264 quality 0 made it bigger than the original"); err != nil {
		t.Fatal(err)
	}
	finished := time.Now().Add(-time.Minute)
	job := Job{
		ID: "history-job", Status: "completed", CreatedAt: finished.Add(-time.Minute), FinishedAt: &finished,
		Settings: CompressionSettings{CRF: 0, VideoEncoder: "libx264", Preset: "medium", Audio: "none", Container: "mp4", Postfix: "_squeezed", Mode: "sequential", Parallelism: 1},
		Tasks: []Task{
			{
				ID: "x", InputPath: "x.mp4", OutputPath: "x_squeezed.mp4", Name: "x.mp4", State: "completed",
				InputBytes: inputInfo.Size(), OutputBytes: int64(len(compressed)), FinishedAt: &finished,
			},
			{ID: "y", InputPath: "y.mp4", OutputPath: "y_squeezed.mp4", Name: "y.mp4", State: "failed", OutputGrew: true, FinishedAt: &finished},
		},
	}
	if err := server.store.saveJob(ctx, first, job); err != nil {
		t.Fatal(err)
	}

	setRoot(first, second)
	moved, ok := listJob(job.ID)
	if !ok {
		t.Fatal("job history disappeared after adding a folder")
	}
	if moved.Tasks[0].InputPath != "A/x.mp4" || moved.Tasks[0].OutputPath != "A/x_squeezed.mp4" ||
		moved.Tasks[1].InputPath != "A/y.mp4" || !moved.Tasks[1].OutputGrew {
		t.Fatalf("job paths were not converted: %#v", moved.Tasks)
	}
	videos := scan()
	if grown := videos["A/y.mp4"]; grown.OutputGrewAt == nil || !strings.Contains(grown.OutputGrewNote, "libx264 quality 0") {
		t.Fatalf("grown mark was lost after adding a folder: %#v", grown)
	}
	if videos["A/x.mp4"].OutputGrewAt != nil {
		t.Fatal("a file that never grew is marked")
	}

	var approved Task
	postJSON(t, handler, "/api/reviews/delete-original", map[string]any{
		"jobId": job.ID, "taskId": "x", "confirm": true,
	}, http.StatusOK, &approved)
	if !approved.UndoAvailable || !strings.HasPrefix(approved.RecycledPath, "A/"+squeezeTrashDirectory+"/files/") {
		t.Fatalf("approve on a converted job: %#v", approved)
	}

	setRoot(first)
	back, ok := listJob(job.ID)
	if !ok || back.Tasks[0].InputPath != "x.mp4" || !strings.HasPrefix(back.Tasks[0].RecycledPath, squeezeTrashDirectory+"/files/") {
		t.Fatalf("job was not converted back to the single folder: %#v", back)
	}
	var undone Task
	postJSON(t, handler, "/api/reviews/undo", map[string]any{"jobId": job.ID, "taskId": "x"}, http.StatusOK, &undone)
	if undone.ReviewDecision != "" || undone.UndoAvailable {
		t.Fatalf("undo of a review made in another library: %#v", undone)
	}
	if _, err := os.Stat(filepath.Join(first, "x.mp4")); err != nil {
		t.Fatalf("original was not restored: %v", err)
	}
	var keptBoth Task
	postJSON(t, handler, "/api/reviews/keep-both", map[string]any{"jobId": job.ID, "taskId": "x"}, http.StatusOK, &keptBoth)
	if keptBoth.ReviewDecision != "kept_both" {
		t.Fatalf("keep both: %#v", keptBoth)
	}

	missingKey := first + libraryKeySeparator + gone
	if _, err := server.store.touchFolder(ctx, missingKey, missingKey, "A + C"); err != nil {
		t.Fatal(err)
	}
	if err := server.store.saveJob(ctx, missingKey, Job{
		ID: "orphan-job", Status: "completed", CreatedAt: finished,
		Tasks: []Task{{ID: "z", InputPath: "C/z.mp4", OutputPath: "C/z_squeezed.mp4", State: "completed"}},
	}); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(gone); err != nil {
		t.Fatal(err)
	}

	deleteJSON(t, handler, "/api/jobs/"+job.ID, http.StatusOK)
	setRoot(first, second)
	if _, ok := listJob(job.ID); ok {
		t.Fatal("cleared job came back")
	}
	if _, ok := listJob("orphan-job"); ok {
		t.Fatal("a job from a deleted folder was listed")
	}
	if grown := scan()["A/y.mp4"]; grown.OutputGrewAt == nil {
		t.Fatal("grown mark was lost after clearing the job and adding a folder")
	}
}
