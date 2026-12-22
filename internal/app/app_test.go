package app

import (
	"bytes"
	"context"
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

func TestEstimateSamplePlan(t *testing.T) {
	starts, sampleDuration := estimateSamplePlan(100)
	if len(starts) != 3 || sampleDuration != 4 {
		t.Fatalf("unexpected long-video sample plan: starts=%v duration=%v", starts, sampleDuration)
	}
	if starts[0] < 0 || starts[2]+sampleDuration > 100 {
		t.Fatalf("sample plan exceeded the media duration: %v", starts)
	}
	starts, sampleDuration = estimateSamplePlan(2)
	if len(starts) != 1 || starts[0] != 0 || sampleDuration != 2 {
		t.Fatalf("unexpected short-video sample plan: starts=%v duration=%v", starts, sampleDuration)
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

	dataDir := t.TempDir()
	unconfigured, err := NewWithOptions("", Options{DataDir: dataDir})
	if err != nil {
		t.Fatal(err)
	}
	defer unconfigured.Close()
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
	if scan.Probed != 3 || scan.Reused != 0 {
		t.Fatalf("unexpected cold scan stats: %#v", scan)
	}
	for _, video := range scan.Videos {
		if video.IndexStatus != "new" {
			t.Fatalf("cold scan video was not marked new: %#v", video)
		}
	}

	var warmScan ScanResult
	postJSON(t, handler, "/api/scan", map[string]any{
		"path": ".", "recursive": true,
	}, http.StatusOK, &warmScan)
	if warmScan.Probed != 0 || warmScan.Reused != 3 {
		t.Fatalf("unchanged videos were not reused from the index: %#v", warmScan)
	}

	var mediaInfo MediaInfo
	getJSON(t, handler, "/api/media-info?path=nested/sample.mp4", &mediaInfo)
	if mediaInfo.Bitrate <= 0 || len(mediaInfo.Streams) != 2 {
		t.Fatalf("unexpected media info: %#v", mediaInfo)
	}
	videoStream, audioStream := mediaInfo.Streams[0], mediaInfo.Streams[1]
	if videoStream.Type != "video" || videoStream.Codec != "h264" || videoStream.Tag != "avc1" || videoStream.Width != 320 || videoStream.FPS != 24 {
		t.Fatalf("unexpected video stream info: %#v", videoStream)
	}
	if audioStream.Type != "audio" || audioStream.Codec != "aac" || audioStream.SampleRate != 44100 || audioStream.Channels != 1 {
		t.Fatalf("unexpected audio stream info: %#v", audioStream)
	}
	for _, video := range warmScan.Videos {
		if video.IndexStatus != "unchanged" {
			t.Fatalf("warm scan video was not marked unchanged: %#v", video)
		}
	}

	changedTime := time.Now().Add(2 * time.Second)
	if err := os.Chtimes(input, changedTime, changedTime); err != nil {
		t.Fatal(err)
	}
	var changedScan ScanResult
	postJSON(t, handler, "/api/scan", map[string]any{
		"path": ".", "recursive": true,
	}, http.StatusOK, &changedScan)
	if changedScan.Probed != 1 || changedScan.Reused != 2 {
		t.Fatalf("changed file was not selectively re-probed: %#v", changedScan)
	}
	changedCount := 0
	for _, video := range changedScan.Videos {
		if video.IndexStatus == "changed" {
			changedCount++
		}
	}
	if changedCount != 1 {
		t.Fatalf("expected one changed index status, got %#v", changedScan.Videos)
	}
	var nestedScan ScanResult
	postJSON(t, handler, "/api/scan", map[string]any{
		"path": "nested", "recursive": false,
	}, http.StatusOK, &nestedScan)
	if nestedScan.Probed != 0 || nestedScan.Reused != 2 {
		t.Fatalf("nested scan did not reuse indexed metadata: %#v", nestedScan)
	}
	var scannedHealth struct {
		ScanPath  string `json:"scanPath"`
		Recursive bool   `json:"recursive"`
	}
	getJSON(t, handler, "/api/health", &scannedHealth)
	if scannedHealth.ScanPath != "nested" || scannedHealth.Recursive {
		t.Fatalf("health did not reflect the latest scan settings: %#v", scannedHealth)
	}
	var indexedFolders struct {
		Folders []RecentFolder `json:"folders"`
	}
	getJSON(t, handler, "/api/recent-folders", &indexedFolders)
	if len(indexedFolders.Folders) != 1 ||
		indexedFolders.Folders[0].VideoCount != 3 ||
		indexedFolders.Folders[0].LastScannedAt == nil {
		t.Fatalf("indexed folder summary was not persisted: %#v", indexedFolders.Folders)
	}

	settings := CompressionSettings{
		CRF:          30,
		VideoEncoder: "libx264",
		Preset:       "ultrafast",
		Audio:        "aac",
		AudioBitrate: 96,
		Container:    "mp4",
		Postfix:      "_squeezed",
		Mode:         "parallel",
		Parallelism:  2,
	}
	var estimate CompressionEstimate
	postJSON(t, handler, "/api/estimates", EstimateRequest{
		Path: "nested/sample.mp4", Settings: settings,
	}, http.StatusOK, &estimate)
	if estimate.Cached || estimate.ProjectedBytes <= 0 || estimate.SampleCount == 0 ||
		estimate.TotalSampleSeconds <= 0 || estimate.EncodingSpeed <= 0 {
		t.Fatalf("unexpected compression estimate: %#v", estimate)
	}
	var cachedEstimate CompressionEstimate
	postJSON(t, handler, "/api/estimates", EstimateRequest{
		Path: "nested/sample.mp4", Settings: settings,
	}, http.StatusOK, &cachedEstimate)
	if !cachedEstimate.Cached || cachedEstimate.ProjectedBytes != estimate.ProjectedBytes {
		t.Fatalf("estimate cache was not reused: first=%#v cached=%#v", estimate, cachedEstimate)
	}
	changedSettings := settings
	changedSettings.CRF = 31
	var refreshedEstimate CompressionEstimate
	postJSON(t, handler, "/api/estimates", EstimateRequest{
		Path: "nested/sample.mp4", Settings: changedSettings,
	}, http.StatusOK, &refreshedEstimate)
	if refreshedEstimate.Cached {
		t.Fatal("changing compression settings unexpectedly reused a cached estimate")
	}

	request := JobRequest{
		Paths:    []string{"nested/sample.mp4", "nested/deeper/sample-two.mkv", "nested/sample-three.mp4"},
		Settings: settings,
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
	deleteJSON(t, handler, "/api/recovery", http.StatusBadRequest)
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
	if !rejected.Rejected || !rejected.UndoAvailable || rejected.TrashRecordID == 0 {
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
	var undoneReject Task
	postJSON(t, handler, "/api/reviews/undo", map[string]any{
		"jobId": accepted.ID, "taskId": rejectedTask.ID,
	}, http.StatusOK, &undoneReject)
	if undoneReject.Rejected || undoneReject.ReviewDecision != "" || undoneReject.UndoAvailable {
		t.Fatalf("rejected output undo did not reset review state: %#v", undoneReject)
	}
	if _, err := os.Stat(filepath.Join(root, filepath.FromSlash(rejectedTask.OutputPath))); err != nil {
		t.Fatalf("undo did not restore the compressed output: %v", err)
	}
	postJSON(t, handler, "/api/reviews/reject", map[string]any{
		"jobId": accepted.ID, "taskId": rejectedTask.ID, "confirm": true,
	}, http.StatusOK, &rejected)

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

	outputAbs := filepath.Join(root, filepath.FromSlash(task.OutputPath))
	changed, err := os.OpenFile(outputAbs, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := changed.Write([]byte{0}); err != nil {
		t.Fatal(err)
	}
	changed.Close()
	postJSON(t, handler, "/api/reviews/delete-original", map[string]any{
		"jobId": accepted.ID, "taskId": task.ID, "confirm": true,
	}, http.StatusBadRequest, nil)
	if _, err := os.Stat(input); err != nil {
		t.Fatalf("approving a changed output removed the original: %v", err)
	}
	if err := os.Truncate(outputAbs, task.OutputBytes); err != nil {
		t.Fatal(err)
	}

	var deleted Task
	postJSON(t, handler, "/api/reviews/delete-original", map[string]any{
		"jobId": accepted.ID, "taskId": task.ID, "confirm": true,
	}, http.StatusOK, &deleted)
	if !deleted.OriginalDeleted || !deleted.UndoAvailable || deleted.TrashRecordID == 0 {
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
	var undoneApproval Task
	postJSON(t, handler, "/api/reviews/undo", map[string]any{
		"jobId": accepted.ID, "taskId": task.ID,
	}, http.StatusOK, &undoneApproval)
	if undoneApproval.OriginalDeleted || undoneApproval.ReviewDecision != "" || undoneApproval.UndoAvailable {
		t.Fatalf("approved-original undo did not reset review state: %#v", undoneApproval)
	}
	if _, err := os.Stat(input); err != nil {
		t.Fatalf("undo did not restore the original: %v", err)
	}
	postJSON(t, handler, "/api/reviews/delete-original", map[string]any{
		"jobId": accepted.ID, "taskId": task.ID, "confirm": true,
	}, http.StatusOK, &deleted)

	var reviewed Job
	getJSON(t, handler, "/api/jobs/"+accepted.ID, &reviewed)
	for _, reviewedTask := range reviewed.Tasks {
		if reviewedTask.ReviewDecision == "" || reviewedTask.ReviewedAt == nil {
			t.Fatalf("task remained pending after review: %#v", reviewedTask)
		}
	}
	var cleanupState struct {
		Mode     string         `json:"mode"`
		Recovery RecoveryStatus `json:"recovery"`
	}
	getJSON(t, handler, "/api/settings/cleanup", &cleanupState)
	if cleanupState.Mode != cleanupModeRecovery || cleanupState.Recovery.Count != 2 {
		t.Fatalf("unexpected recovery state: %#v", cleanupState)
	}
	var cleanupResult RecoveryCleanupResult
	deleteJSONResponse(t, handler, "/api/recovery", http.StatusOK, &cleanupResult)
	if cleanupResult.Removed != 2 || cleanupResult.FreedBytes <= 0 {
		t.Fatalf("recovery folder was not cleaned: %#v", cleanupResult)
	}
	getJSON(t, handler, "/api/jobs/"+accepted.ID, &reviewed)
	for _, reviewedTask := range reviewed.Tasks {
		if reviewedTask.UndoAvailable {
			t.Fatalf("cleaned recovery item still offered undo: %#v", reviewedTask)
		}
		if reviewedTask.ReviewDecision != "kept_both" &&
			reviewedTask.CleanupMode != "recovery_purged" {
			t.Fatalf("cleaned review action was not marked permanent: %#v", reviewedTask)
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
	var permanentSettings CleanupSettings
	putJSON(t, handler, "/api/settings/cleanup", CleanupSettings{
		Mode: cleanupModePermanent,
	}, http.StatusOK, &permanentSettings)
	if permanentSettings.Mode != cleanupModePermanent {
		t.Fatalf("cleanup mode was not updated: %#v", permanentSettings)
	}
	postJSON(t, handler, "/api/reviews/reject", map[string]any{
		"jobId": hevcJob.ID, "taskId": hevcJob.Tasks[0].ID,
		"cleanupMode": cleanupModeRecovery, "confirm": true,
	}, http.StatusBadRequest, nil)
	if _, err := os.Stat(filepath.Join(root, filepath.FromSlash(hevcJob.Tasks[0].OutputPath))); err != nil {
		t.Fatalf("cleanup-mode mismatch removed the output: %v", err)
	}
	var permanentlyRejected Task
	postJSON(t, handler, "/api/reviews/reject", map[string]any{
		"jobId": hevcJob.ID, "taskId": hevcJob.Tasks[0].ID,
		"cleanupMode": cleanupModePermanent, "confirm": true,
	}, http.StatusOK, &permanentlyRejected)
	if !permanentlyRejected.Rejected || permanentlyRejected.UndoAvailable ||
		permanentlyRejected.CleanupMode != cleanupModePermanent {
		t.Fatalf("permanent rejection was not recorded correctly: %#v", permanentlyRejected)
	}
	if _, err := os.Stat(filepath.Join(root, filepath.FromSlash(hevcJob.Tasks[0].OutputPath))); !os.IsNotExist(err) {
		t.Fatalf("permanently rejected output still exists: %v", err)
	}

	if err := unconfigured.Close(); err != nil {
		t.Fatal(err)
	}
	restarted, err := NewWithOptions(root, Options{DataDir: dataDir})
	if err != nil {
		t.Fatal(err)
	}
	defer restarted.Close()
	var persistedJobs struct {
		Jobs []Job `json:"jobs"`
	}
	getJSON(t, restarted.Routes(), "/api/jobs", &persistedJobs)
	if len(persistedJobs.Jobs) != 2 {
		t.Fatalf("jobs did not survive restart: %#v", persistedJobs.Jobs)
	}
	getJSON(t, restarted.Routes(), "/api/settings/cleanup", &cleanupState)
	if cleanupState.Mode != cleanupModePermanent {
		t.Fatalf("cleanup mode did not survive restart: %#v", cleanupState)
	}
	foundReviewed := false
	for _, persisted := range persistedJobs.Jobs {
		for _, task := range persisted.Tasks {
			foundReviewed = foundReviewed || task.ReviewDecision != ""
		}
	}
	if !foundReviewed {
		t.Fatalf("review state did not survive restart: %#v", persistedJobs.Jobs)
	}
	deleteJSON(t, restarted.Routes(), "/api/jobs/"+hevcJob.ID, http.StatusOK)
	getJSON(t, restarted.Routes(), "/api/jobs", &persistedJobs)
	if len(persistedJobs.Jobs) != 1 {
		t.Fatalf("cleared job remained in history: %#v", persistedJobs.Jobs)
	}
}

func TestRecentFolderSurvivesRestart(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not installed")
	}
	if _, err := exec.LookPath("ffprobe"); err != nil {
		t.Skip("ffprobe not installed")
	}
	root := t.TempDir()
	dataDir := t.TempDir()
	first, err := NewWithOptions(root, Options{DataDir: dataDir})
	if err != nil {
		t.Fatal(err)
	}
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}

	restarted, err := NewWithOptions("", Options{DataDir: dataDir})
	if err != nil {
		t.Fatal(err)
	}
	defer restarted.Close()
	if restarted.Root() != root {
		t.Fatalf("restart restored %q, want %q", restarted.Root(), root)
	}
	var recent struct {
		Folders []RecentFolder `json:"folders"`
	}
	getJSON(t, restarted.Routes(), "/api/recent-folders", &recent)
	if len(recent.Folders) != 1 || recent.Folders[0].Path != root || !recent.Folders[0].Active {
		t.Fatalf("unexpected recent folders: %#v", recent.Folders)
	}
}

func TestSavedFiltersSurviveRestart(t *testing.T) {
	dataDir := t.TempDir()
	store, err := openLibraryStore(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	saved, err := store.saveFilter(ctx, "Large 4K", json.RawMessage(`{"minSizeMB":1000,"resolution":"4k"}`))
	if err != nil {
		t.Fatal(err)
	}
	if saved.ID == 0 || saved.Name != "Large 4K" {
		t.Fatalf("unexpected saved filter: %#v", saved)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}

	restarted, err := openLibraryStore(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	defer restarted.Close()
	filters, err := restarted.savedFilters(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(filters) != 1 || filters[0].Name != "Large 4K" ||
		!strings.Contains(string(filters[0].Filters), `"minSizeMB":1000`) {
		t.Fatalf("saved filter did not survive restart: %#v", filters)
	}
	if err := restarted.deleteFilter(ctx, filters[0].ID); err != nil {
		t.Fatal(err)
	}
	filters, err = restarted.savedFilters(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(filters) != 0 {
		t.Fatalf("deleted filter still exists: %#v", filters)
	}
}

func TestRunningJobRecoversAsInterrupted(t *testing.T) {
	root := t.TempDir()
	store, err := openLibraryStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	ctx := context.Background()
	if _, err := store.touchFolder(ctx, root, root, filepath.Base(root)); err != nil {
		t.Fatal(err)
	}
	started := time.Now().Add(-time.Minute)
	job := Job{
		ID:        "recover-me",
		Status:    "running",
		CreatedAt: started,
		Settings: CompressionSettings{
			CRF: 23, VideoEncoder: "libx264", Preset: "medium",
			Audio: "aac", AudioBitrate: 128, Container: "mp4",
			Postfix: "_squeezed", Mode: "sequential", Parallelism: 1,
		},
		Tasks: []Task{{
			ID: "task-one", InputPath: "input.mp4", OutputPath: "input_squeezed.mp4",
			State: "running", StartedAt: &started,
		}},
	}
	if err := store.saveJob(ctx, root, job); err != nil {
		t.Fatal(err)
	}
	fs, err := newSandbox(root)
	if err != nil {
		t.Fatal(err)
	}
	manager, err := newJobManager(fs, map[string]EncoderCapability{}, store)
	if err != nil {
		t.Fatal(err)
	}
	recovered, ok := manager.get(job.ID)
	if !ok || recovered.Status != "interrupted" || !recovered.Paused ||
		len(recovered.Tasks) != 1 || recovered.Tasks[0].State != "interrupted" {
		t.Fatalf("running job was not recovered safely: %#v", recovered)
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

func deleteJSON(t *testing.T, handler http.Handler, path string, expected int) {
	t.Helper()
	request := httptest.NewRequest(http.MethodDelete, path, nil)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != expected {
		var apiError map[string]any
		_ = json.NewDecoder(response.Body).Decode(&apiError)
		t.Fatalf("DELETE %s returned %d: %#v", path, response.Code, apiError)
	}
}

func deleteJSONResponse(t *testing.T, handler http.Handler, path string, expected int, target any) {
	t.Helper()
	request := httptest.NewRequest(http.MethodDelete, path, nil)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != expected {
		var apiError map[string]any
		_ = json.NewDecoder(response.Body).Decode(&apiError)
		t.Fatalf("DELETE %s returned %d: %#v", path, response.Code, apiError)
	}
	if target != nil {
		if err := json.NewDecoder(response.Body).Decode(target); err != nil {
			t.Fatal(err)
		}
	}
}

func putJSON(t *testing.T, handler http.Handler, path string, payload any, expected int, target any) {
	t.Helper()
	body, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest(http.MethodPut, path, bytes.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != expected {
		var apiError map[string]any
		_ = json.NewDecoder(response.Body).Decode(&apiError)
		t.Fatalf("PUT %s returned %d: %#v", path, response.Code, apiError)
	}
	if target != nil {
		if err := json.NewDecoder(response.Body).Decode(target); err != nil {
			t.Fatal(err)
		}
	}
}
