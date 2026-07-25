package app

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestSandboxRejectsEscapes(t *testing.T) {
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "nested"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "nested", "clip.mp4"), []byte("fixture"), 0o644); err != nil {
		t.Fatal(err)
	}
	fs, err := newSandbox(root)
	if err != nil {
		t.Fatal(err)
	}
	if _, clean, err := fs.resolve("nested/clip.mp4"); err != nil || clean != "nested/clip.mp4" {
		t.Fatalf("safe path failed: clean=%q err=%v", clean, err)
	}
	for _, unsafe := range []string{"../outside.mp4", "/etc/passwd", "nested/../../outside.mp4"} {
		if _, _, err := fs.resolve(unsafe); err == nil {
			t.Errorf("expected %q to be rejected", unsafe)
		}
	}
	if runtime.GOOS != "windows" {
		outside := t.TempDir()
		if err := os.Symlink(outside, filepath.Join(root, "escape")); err != nil {
			t.Fatal(err)
		}
		if _, _, err := fs.resolve("escape"); err == nil {
			t.Error("expected a symlink outside the root to be rejected")
		}
	}
}

func TestBuildOutputPath(t *testing.T) {
	got := buildOutputPath("nested/archive.family.v1.mov", "_small", "mp4")
	if got != "nested/archive.family.v1_small.mp4" {
		t.Fatalf("unexpected output path: %q", got)
	}
}

func TestLooksLikeWSL(t *testing.T) {
	for _, release := range []string{
		"6.6.87.2-microsoft-standard-WSL2",
		"4.4.0-19041-Microsoft",
		"linux-wsl-custom",
	} {
		if !looksLikeWSL(release) {
			t.Errorf("expected %q to be detected as WSL", release)
		}
	}
	if looksLikeWSL("6.8.0-generic") {
		t.Error("ordinary Linux kernel was detected as WSL")
	}
}

func TestLooksLikeWindowsPath(t *testing.T) {
	for _, path := range []string{`C:\Users\person\Videos`, `d:/Media`, `\\server\share`} {
		if !looksLikeWindowsPath(path) {
			t.Errorf("expected %q to be detected as a Windows path", path)
		}
	}
	for _, path := range []string{"/mnt/c/Users/person/Videos", "/home/person/Videos", "relative/path"} {
		if looksLikeWindowsPath(path) {
			t.Errorf("did not expect %q to be detected as a Windows path", path)
		}
	}
}

func TestVideoEncoderArgs(t *testing.T) {
	settings := CompressionSettings{CRF: 24, Preset: "slow"}
	tests := []struct {
		name       string
		capability EncoderCapability
		want       string
		notWant    string
	}{
		{
			name:       "software CRF",
			capability: EncoderCapability{ID: "libx265", QualityMode: "crf"},
			want:       "-crf 24",
			notWant:    "-cq:v",
		},
		{
			name:       "NVIDIA constant quality",
			capability: EncoderCapability{ID: "hevc_nvenc", QualityMode: "nvenc"},
			want:       "-cq:v 24",
			notWant:    "-crf",
		},
		{
			name:       "Intel global quality",
			capability: EncoderCapability{ID: "hevc_qsv", QualityMode: "qsv"},
			want:       "-global_quality:v 24",
			notWant:    "-crf",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			command := strings.Join(videoEncoderArgs(settings, test.capability), " ")
			if !strings.Contains(command, test.want) {
				t.Errorf("encoder args %q do not contain %q", command, test.want)
			}
			if strings.Contains(command, test.notWant) {
				t.Errorf("encoder args %q unexpectedly contain %q", command, test.notWant)
			}
		})
	}
}

func TestNormalizeEnteredRootOnWSL(t *testing.T) {
	if !isWSL() {
		t.Skip("WSL-specific path conversion")
	}
	converted, err := normalizeEnteredRoot(`C:\Windows`)
	if err != nil {
		t.Fatal(err)
	}
	if converted != "/mnt/c/Windows" {
		t.Fatalf("Windows path converted to %q", converted)
	}
}

func TestCompressionLifecycleAPI(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not installed")
	}
	if _, err := exec.LookPath("ffprobe"); err != nil {
		t.Skip("ffprobe not installed")
	}

	unconfigured, err := New("")
	if err != nil {
		t.Fatal(err)
	}
	var initialHealth struct {
		RootSelected bool                `json:"rootSelected"`
		Encoders     []EncoderCapability `json:"encoders"`
	}
	getJSON(t, unconfigured.Routes(), "/api/health", &initialHealth)
	if initialHealth.RootSelected {
		t.Fatal("server unexpectedly selected a media root")
	}
	encoderIDs := make(map[string]bool)
	for _, encoder := range initialHealth.Encoders {
		encoderIDs[encoder.ID] = true
	}
	if !encoderIDs["libx264"] || !encoderIDs["libx265"] {
		t.Fatalf("expected software H.264 and H.265 encoders, got %#v", initialHealth.Encoders)
	}

	root := t.TempDir()
	nested := filepath.Join(root, "nested")
	if err := os.Mkdir(nested, 0o755); err != nil {
		t.Fatal(err)
	}
	input := filepath.Join(nested, "sample.mp4")
	generate := exec.Command(
		"ffmpeg",
		"-hide_banner", "-loglevel", "error",
		"-f", "lavfi", "-i", "testsrc2=size=320x180:rate=24",
		"-f", "lavfi", "-i", "sine=frequency=800:sample_rate=44100",
		"-t", "1.5",
		"-c:v", "libx264", "-preset", "ultrafast",
		"-c:a", "aac",
		"-y", input,
	)
	if output, err := generate.CombinedOutput(); err != nil {
		t.Fatalf("generate fixture: %v\n%s", err, output)
	}
	deeper := filepath.Join(nested, "deeper")
	if err := os.Mkdir(deeper, 0o755); err != nil {
		t.Fatal(err)
	}
	secondInput := filepath.Join(deeper, "sample-two.mkv")
	fixtureBytes, err := os.ReadFile(input)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(secondInput, fixtureBytes, 0o644); err != nil {
		t.Fatal(err)
	}
	thirdInput := filepath.Join(nested, "sample-three.mp4")
	if err := os.WriteFile(thirdInput, fixtureBytes, 0o644); err != nil {
		t.Fatal(err)
	}

	handler := unconfigured.Routes()

	uiRequest := httptest.NewRequest(http.MethodGet, "/", nil)
	uiResponse := httptest.NewRecorder()
	handler.ServeHTTP(uiResponse, uiRequest)
	if uiResponse.Code != http.StatusOK || !strings.Contains(uiResponse.Body.String(), "Squeeze") {
		t.Fatalf("embedded UI was not served: status=%d", uiResponse.Code)
	}

	var configuredHealth struct {
		RootSelected bool   `json:"rootSelected"`
		Root         string `json:"root"`
	}
	postJSON(t, handler, "/api/root", map[string]any{"path": root}, http.StatusOK, &configuredHealth)
	if !configuredHealth.RootSelected || configuredHealth.Root != root {
		t.Fatalf("media root was not configured through the API: %#v", configuredHealth)
	}

	var scan ScanResult
	postJSON(t, handler, "/api/scan", map[string]any{
		"path": ".", "recursive": true,
	}, http.StatusOK, &scan)
	if len(scan.Videos) != 3 {
		t.Fatalf("expected three nested videos, got %#v", scan)
	}
	if scan.Videos[0].Width != 320 || scan.Videos[0].Duration <= 0 {
		t.Fatalf("unexpected probe metadata: %#v", scan.Videos[0])
	}

	request := JobRequest{
		Paths: []string{"nested/sample.mp4", "nested/deeper/sample-two.mkv", "nested/sample-three.mp4"},
		Settings: CompressionSettings{
			CRF:          30,
			VideoEncoder: "libx264",
			Preset:       "ultrafast",
			Audio:        "aac",
			AudioBitrate: 96,
			Container:    "mp4",
			Postfix:      "_squeezed",
			Mode:         "parallel",
			Parallelism:  2,
		},
	}
	var accepted Job
	postJSON(t, handler, "/api/jobs", request, http.StatusAccepted, &accepted)
	if accepted.ID == "" || len(accepted.Tasks) != 3 {
		t.Fatalf("unexpected accepted job: %#v", accepted)
	}

	var finished Job
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		getJSON(t, handler, "/api/jobs/"+accepted.ID, &finished)
		if finished.Status == "completed" || finished.Status == "completed_with_errors" {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if finished.Status != "completed" {
		t.Fatalf("job did not complete successfully: %#v", finished)
	}
	task := finished.Tasks[0]
	for _, completed := range finished.Tasks {
		if completed.Progress != 1 || completed.OutputBytes == 0 {
			t.Fatalf("output was not recorded: %#v", completed)
		}
		if _, err := os.Stat(filepath.Join(root, filepath.FromSlash(completed.OutputPath))); err != nil {
			t.Fatalf("output file missing: %v", err)
		}
	}

	thumbnailRequest := httptest.NewRequest(http.MethodGet, "/api/thumbnail?path=nested%2Fsample_squeezed.mp4", nil)
	thumbnailResponse := httptest.NewRecorder()
	handler.ServeHTTP(thumbnailResponse, thumbnailRequest)
	if thumbnailResponse.Code != http.StatusOK {
		t.Fatalf("thumbnail status: %d (%s)", thumbnailResponse.Code, thumbnailResponse.Body.String())
	}

	rejectedTask := finished.Tasks[1]
	var rejected Task
	postJSON(t, handler, "/api/reviews/reject", map[string]any{
		"jobId": accepted.ID, "taskId": rejectedTask.ID, "confirm": true,
	}, http.StatusOK, &rejected)
	if !rejected.Rejected {
		t.Fatal("compressed output was not marked rejected")
	}
	if _, err := os.Stat(filepath.Join(root, filepath.FromSlash(rejectedTask.OutputPath))); !os.IsNotExist(err) {
		t.Fatalf("rejected output still exists or stat failed unexpectedly: %v", err)
	}
	if _, err := os.Stat(secondInput); err != nil {
		t.Fatalf("rejecting the compressed output removed its original: %v", err)
	}
	if rejected.ReviewDecision != "rejected" || rejected.ReviewedAt == nil {
		t.Fatalf("rejection decision was not recorded: %#v", rejected)
	}

	keptTask := finished.Tasks[2]
	var kept Task
	postJSON(t, handler, "/api/reviews/keep-both", map[string]any{
		"jobId": accepted.ID, "taskId": keptTask.ID,
	}, http.StatusOK, &kept)
	if kept.ReviewDecision != "kept_both" || kept.ReviewedAt == nil {
		t.Fatalf("keep-both decision was not recorded: %#v", kept)
	}
	if _, err := os.Stat(thirdInput); err != nil {
		t.Fatalf("keeping both removed the original: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, filepath.FromSlash(keptTask.OutputPath))); err != nil {
		t.Fatalf("keeping both removed the compressed output: %v", err)
	}

	var deleted Task
	postJSON(t, handler, "/api/reviews/delete-original", map[string]any{
		"jobId": accepted.ID, "taskId": task.ID, "confirm": true,
	}, http.StatusOK, &deleted)
	if !deleted.OriginalDeleted {
		t.Fatal("original was not marked deleted")
	}
	if deleted.ReviewDecision != "approved" || deleted.ReviewedAt == nil {
		t.Fatalf("approval decision was not recorded: %#v", deleted)
	}
	if _, err := os.Stat(input); !os.IsNotExist(err) {
		t.Fatalf("original still exists or stat failed unexpectedly: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, filepath.FromSlash(task.OutputPath))); err != nil {
		t.Fatalf("compressed output was removed: %v", err)
	}

	var reviewed Job
	getJSON(t, handler, "/api/jobs/"+accepted.ID, &reviewed)
	for _, reviewedTask := range reviewed.Tasks {
		if reviewedTask.ReviewDecision == "" || reviewedTask.ReviewedAt == nil {
			t.Fatalf("task remained pending after review: %#v", reviewedTask)
		}
	}

	hevcRequest := JobRequest{
		Paths: []string{"nested/sample-three.mp4"},
		Settings: CompressionSettings{
			CRF:          30,
			VideoEncoder: "libx265",
			Preset:       "ultrafast",
			Audio:        "aac",
			AudioBitrate: 96,
			Container:    "mp4",
			Postfix:      "_hevc",
			Mode:         "sequential",
			Parallelism:  1,
		},
	}
	var hevcJob Job
	postJSON(t, handler, "/api/jobs", hevcRequest, http.StatusAccepted, &hevcJob)
	deadline = time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		getJSON(t, handler, "/api/jobs/"+hevcJob.ID, &hevcJob)
		if hevcJob.Status == "completed" || hevcJob.Status == "completed_with_errors" {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if hevcJob.Status != "completed" || len(hevcJob.Tasks) != 1 || hevcJob.Tasks[0].OutputBytes == 0 {
		t.Fatalf("H.265 job did not complete successfully: %#v", hevcJob)
	}
}

func postJSON(t *testing.T, handler http.Handler, path string, payload any, expected int, target any) {
	t.Helper()
	body, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != expected {
		var apiError map[string]any
		_ = json.NewDecoder(response.Body).Decode(&apiError)
		t.Fatalf("POST %s returned %d: %#v", path, response.Code, apiError)
	}
	if target != nil {
		if err := json.NewDecoder(response.Body).Decode(target); err != nil {
			t.Fatal(err)
		}
	}
}

func getJSON(t *testing.T, handler http.Handler, path string, target any) {
	t.Helper()
	request := httptest.NewRequest(http.MethodGet, path, nil)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("GET %s returned %d", path, response.Code)
	}
	if err := json.NewDecoder(response.Body).Decode(target); err != nil {
		t.Fatal(err)
	}
}
