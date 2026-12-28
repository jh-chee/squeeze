package app

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func videoFixture(t *testing.T, path, seconds, size string) {
	t.Helper()
	generate := exec.Command(
		"ffmpeg", "-hide_banner", "-loglevel", "error",
		"-f", "lavfi", "-i", "testsrc2=size="+size+":rate=30",
		"-t", seconds, "-c:v", "libx264", "-preset", "ultrafast", "-y", path,
	)
	if output, err := generate.CombinedOutput(); err != nil {
		t.Fatalf("generate fixture: %v\n%s", err, output)
	}
}

// blockingWriter stalls inside the handler on its first write, the way a
// browser that opened a video and stopped reading does.
type blockingWriter struct {
	headers http.Header
	status  int
	started chan struct{}
	release chan struct{}
	once    sync.Once
}

func newBlockingWriter() *blockingWriter {
	return &blockingWriter{
		headers: make(http.Header),
		started: make(chan struct{}),
		release: make(chan struct{}),
	}
}

func (w *blockingWriter) Header() http.Header { return w.headers }

func (w *blockingWriter) WriteHeader(status int) { w.status = status }

func (w *blockingWriter) Write(payload []byte) (int, error) {
	w.once.Do(func() { close(w.started) })
	<-w.release
	return len(payload), nil
}

// Clearing a cancelled job while its encode is still stopping used to remove
// the job from the map and crash the process from the encode goroutine.
func TestClearIsRefusedWhileAnEncodeIsStopping(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not installed")
	}
	root := t.TempDir()
	input := filepath.Join(root, "clip.mp4")
	videoFixture(t, input, "30", "1280x720")

	store, err := openLibraryStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if _, err := store.touchFolder(t.Context(), root, root, filepath.Base(root)); err != nil {
		t.Fatal(err)
	}
	fs, err := newSandbox(root)
	if err != nil {
		t.Fatal(err)
	}
	_, byID, err := discoverEncoders()
	if err != nil {
		t.Fatal(err)
	}
	manager, err := newJobManager(fs, byID, store)
	if err != nil {
		t.Fatal(err)
	}
	defer manager.shutdown()

	job, err := manager.create(t.Context(), JobRequest{
		Paths: []string{"clip.mp4"},
		Settings: CompressionSettings{
			CRF: 30, VideoEncoder: "libx264", Preset: "veryslow",
			Audio: "none", Container: "mp4", Postfix: "_squeezed",
			Mode: "sequential", Parallelism: 1,
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		current, _ := manager.get(job.ID)
		if current.Tasks[0].State == "running" && current.Tasks[0].Progress > 0 {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}

	if _, err := manager.cancel(job.ID, ""); err != nil {
		t.Fatal(err)
	}
	// The UI offers "Clear from history" the moment the status is cancelled.
	// It must be refused rather than crash the process, and must succeed once
	// the encode has actually stopped.
	cleared := false
	deadline = time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		if err := manager.clear(job.ID); err == nil {
			cleared = true
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if !cleared {
		t.Fatal("a cancelled job never became clearable")
	}
	// Give any surviving encode goroutine a chance to touch the removed job.
	time.Sleep(time.Second)
	if _, ok := manager.get(job.ID); ok {
		t.Fatal("cleared job reappeared")
	}
	persisted, err := store.loadJobs(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for _, stored := range persisted {
		if stored.ID == job.ID {
			t.Fatal("a finishing encode resurrected the cleared job row")
		}
	}
	if _, err := os.Stat(input); err != nil {
		t.Fatalf("the original was lost: %v", err)
	}
}

// An open /api/media stream must not hold a lock that blocks unrelated
// requests, even while a media-root change is waiting to be applied.
func TestOpenStreamDoesNotBlockOtherRequests(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not installed")
	}
	root := t.TempDir()
	videoFixture(t, filepath.Join(root, "clip.mp4"), "5", "640x360")

	server, err := NewWithOptions(root, Options{DataDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()
	handler := server.Routes()

	stream := newBlockingWriter()
	go handler.ServeHTTP(stream, httptest.NewRequest(http.MethodGet, "/api/media?path=clip.mp4", nil))
	select {
	case <-stream.started:
	case <-time.After(10 * time.Second):
		close(stream.release)
		t.Fatal("the media handler never started writing")
	}
	defer close(stream.release)

	// A root change wants the write lock while the stream is open.
	rootChange := make(chan int, 1)
	go func() {
		body := strings.NewReader(`{"path":` + mustQuote(t, t.TempDir()) + `}`)
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, httptest.NewRequest(http.MethodPost, "/api/root", body))
		rootChange <- response.Code
	}()
	time.Sleep(200 * time.Millisecond)

	health := make(chan int, 1)
	go func() {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/api/health", nil))
		health <- response.Code
	}()
	select {
	case status := <-health:
		if status != http.StatusOK {
			t.Fatalf("GET /api/health returned %d while a stream was open", status)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("an open media stream blocked GET /api/health")
	}
	select {
	case <-rootChange:
	case <-time.After(5 * time.Second):
		t.Fatal("an open media stream blocked POST /api/root")
	}
}

func mustQuote(t *testing.T, value string) string {
	t.Helper()
	encoded, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return string(encoded)
}

// A second job queued while the first is encoding must wait for it instead of
// running alongside it.
func TestJobsRunInQueueOrder(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not installed")
	}
	root := t.TempDir()
	for _, name := range []string{"first.mp4", "second.mp4"} {
		videoFixture(t, filepath.Join(root, name), "6", "1280x720")
	}
	store, err := openLibraryStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if _, err := store.touchFolder(t.Context(), root, root, filepath.Base(root)); err != nil {
		t.Fatal(err)
	}
	fs, err := newSandbox(root)
	if err != nil {
		t.Fatal(err)
	}
	_, byID, err := discoverEncoders()
	if err != nil {
		t.Fatal(err)
	}
	manager, err := newJobManager(fs, byID, store)
	if err != nil {
		t.Fatal(err)
	}
	defer manager.shutdown()

	settings := CompressionSettings{
		CRF: 30, VideoEncoder: "libx264", Preset: "veryfast",
		Audio: "none", Container: "mp4", Postfix: "_squeezed",
		Mode: "sequential", Parallelism: 1,
	}
	first, err := manager.create(t.Context(), JobRequest{Paths: []string{"first.mp4"}, Settings: settings})
	if err != nil {
		t.Fatal(err)
	}
	second, err := manager.create(t.Context(), JobRequest{Paths: []string{"second.mp4"}, Settings: settings})
	if err != nil {
		t.Fatal(err)
	}

	sawFirstRunning := false
	deadline := time.Now().Add(60 * time.Second)
	for time.Now().Before(deadline) {
		a, _ := manager.get(first.ID)
		b, _ := manager.get(second.ID)
		firstDone := a.Tasks[0].State == "completed"
		if a.Tasks[0].State == "running" {
			sawFirstRunning = true
		}
		if !firstDone && b.Tasks[0].State != "queued" {
			t.Fatalf("second job started while the first was %s", a.Tasks[0].State)
		}
		if b.Tasks[0].State == "completed" {
			if !sawFirstRunning {
				t.Fatal("never observed the first job running")
			}
			return
		}
		if b.Tasks[0].State == "failed" || a.Tasks[0].State == "failed" {
			t.Fatalf("encode failed: %q %q", a.Tasks[0].Error, b.Tasks[0].Error)
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("jobs did not finish in time")
}

// Two tasks writing the same output used to run side by side, and the one
// that lost the race removed the file the other was still encoding.
func TestCreateRejectsDuplicateOutputs(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not installed")
	}
	root := t.TempDir()
	videoFixture(t, filepath.Join(root, "clip.mp4"), "30", "1280x720")
	videoFixture(t, filepath.Join(root, "clip.mkv"), "1", "320x240")

	store, err := openLibraryStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if _, err := store.touchFolder(t.Context(), root, root, filepath.Base(root)); err != nil {
		t.Fatal(err)
	}
	fs, err := newSandbox(root)
	if err != nil {
		t.Fatal(err)
	}
	_, byID, err := discoverEncoders()
	if err != nil {
		t.Fatal(err)
	}
	manager, err := newJobManager(fs, byID, store)
	if err != nil {
		t.Fatal(err)
	}
	defer manager.shutdown()
	request := func(paths ...string) JobRequest {
		return JobRequest{Paths: paths, Settings: CompressionSettings{
			CRF: 30, VideoEncoder: "libx264", Preset: "veryslow",
			Audio: "none", Container: "mp4", Postfix: "_squeezed",
			Mode: "sequential", Parallelism: 1,
		}}
	}

	if _, err := manager.create(t.Context(), request("clip.mp4", "clip.mkv")); err == nil || !strings.Contains(err.Error(), "would both be saved") {
		t.Fatalf("same output within one request was accepted: %v", err)
	}
	first, err := manager.create(t.Context(), request("clip.mp4"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := manager.create(t.Context(), request("clip.mkv")); err == nil || !strings.Contains(err.Error(), "already the output") {
		t.Fatalf("output of a queued job was accepted again: %v", err)
	}
	if _, err := manager.cancel(first.ID, ""); err != nil {
		t.Fatal(err)
	}
}

// A finished output waiting for review used to be reported as a bare
// "output already exists"; the message now says what to do about it.
func TestCreateRejectsExistingOutput(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not installed")
	}
	root := t.TempDir()
	for _, name := range []string{"clip.mp4", "clip_squeezed.mp4"} {
		if err := os.WriteFile(filepath.Join(root, name), []byte("video"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	store, err := openLibraryStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	fs, err := newSandbox(root)
	if err != nil {
		t.Fatal(err)
	}
	_, byID, err := discoverEncoders()
	if err != nil {
		t.Fatal(err)
	}
	manager, err := newJobManager(fs, byID, store)
	if err != nil {
		t.Fatal(err)
	}
	defer manager.shutdown()

	_, err = manager.create(t.Context(), JobRequest{Paths: []string{"clip.mp4"}, Settings: CompressionSettings{
		CRF: 30, VideoEncoder: "libx264", Preset: "veryfast",
		Audio: "none", Container: "mp4", Postfix: "_squeezed",
		Mode: "sequential", Parallelism: 1,
	}})
	if want := "clip_squeezed.mp4 already exists. Review or remove it first."; err == nil || err.Error() != want {
		t.Fatalf("error = %v, want %q", err, want)
	}
}
