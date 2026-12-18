package app

import (
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// A lossless re-encode of a heavily compressed clip grows past the source. The
// encode must be stopped and the source marked so the library flags it.
func TestEncodeStopsAndMarksSourceWhenOutputGrows(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not installed")
	}
	root := t.TempDir()
	input := filepath.Join(root, "tiny.mp4")
	generate := exec.Command(
		"ffmpeg", "-hide_banner", "-loglevel", "error",
		"-f", "lavfi", "-i", "testsrc2=size=1280x720:rate=30",
		"-t", "60", "-c:v", "libx264", "-preset", "ultrafast", "-crf", "51", "-y", input,
	)
	if output, err := generate.CombinedOutput(); err != nil {
		t.Fatalf("generate fixture: %v\n%s", err, output)
	}

	server, err := NewWithOptions("", Options{DataDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()
	handler := server.Routes()
	postJSON(t, handler, "/api/root", map[string]any{"path": root}, http.StatusOK, nil)
	scan := func() Video {
		var result ScanResult
		postJSON(t, handler, "/api/scan", map[string]any{"path": ".", "recursive": true}, http.StatusOK, &result)
		if len(result.Videos) != 1 {
			t.Fatalf("expected one video, got %#v", result.Videos)
		}
		return result.Videos[0]
	}
	if video := scan(); video.OutputGrewAt != nil {
		t.Fatalf("new file is already marked: %#v", video)
	}

	var job Job
	postJSON(t, handler, "/api/jobs", JobRequest{
		Paths: []string{"tiny.mp4"},
		Settings: CompressionSettings{
			CRF: 0, VideoEncoder: "libx264", Preset: "medium",
			Audio: "none", Container: "mkv", Postfix: "_squeezed",
			Mode: "sequential", Parallelism: 1,
		},
	}, http.StatusAccepted, &job)

	var task Task
	deadline := time.Now().Add(60 * time.Second)
	for time.Now().Before(deadline) {
		getJSON(t, handler, "/api/jobs/"+job.ID, &job)
		task = job.Tasks[0]
		if task.State != "queued" && task.State != "running" {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if task.State != "failed" || !task.OutputGrew || !strings.Contains(task.Error, "bigger than the") {
		t.Fatalf("encode was not stopped for growing: %#v", task)
	}
	if task.Progress >= 0.99 {
		t.Fatalf("encode ran to the end instead of being stopped early: %s", task.Error)
	}
	if _, err := os.Stat(filepath.Join(root, "tiny_squeezed.mkv")); !os.IsNotExist(err) {
		t.Fatalf("partial output was kept: %v", err)
	}

	marked := scan()
	if marked.OutputGrewAt == nil || !strings.Contains(marked.OutputGrewNote, "libx264 quality 0") {
		t.Fatalf("source was not marked after growing: %#v", marked)
	}

	changed := time.Now().Add(2 * time.Second)
	if err := os.Chtimes(input, changed, changed); err != nil {
		t.Fatal(err)
	}
	scan()
	if video := scan(); video.OutputGrewAt != nil {
		t.Fatalf("mark survived a file change: %#v", video)
	}
}
