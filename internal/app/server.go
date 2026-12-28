package app

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jh-chee/squeeze/internal/ui"
)

type Server struct {
	mu           sync.RWMutex
	rootChange   sync.Mutex
	fs           *sandbox
	jobs         *jobManager
	store        *libraryStore
	activeFolder RecentFolder
	thumbDir     string
	encoders     []EncoderCapability
	encoderByID  map[string]EncoderCapability
	closeOnce    sync.Once
	closeErr     error
}

type Options struct {
	DataDir string
}

func New(root string) (*Server, error) {
	return NewWithOptions(root, Options{})
}

func ffmpegInstallHint(goos string) string {
	switch goos {
	case "windows":
		return "winget install Gyan.FFmpeg"
	case "darwin":
		return "brew install ffmpeg"
	default:
		return "sudo apt install ffmpeg (or your distribution's ffmpeg package)"
	}
}

func NewWithOptions(root string, options Options) (*Server, error) {
	for _, tool := range []string{"ffmpeg", "ffprobe"} {
		if _, err := exec.LookPath(tool); err != nil {
			return nil, fmt.Errorf("%s was not found on PATH. Install FFmpeg (it includes ffprobe), then start Squeeze again:\n  %s", tool, ffmpegInstallHint(runtime.GOOS))
		}
	}
	encoders, encoderByID, err := discoverEncoders()
	if err != nil {
		return nil, err
	}
	fpsModeFlag()
	thumbDir := filepath.Join(os.TempDir(), "squeeze-thumbnails")
	if err := os.MkdirAll(thumbDir, 0o755); err != nil {
		return nil, fmt.Errorf("create thumbnail cache: %w", err)
	}
	store, err := openLibraryStore(options.DataDir)
	if err != nil {
		return nil, err
	}
	server := &Server{store: store, thumbDir: thumbDir, encoders: encoders, encoderByID: encoderByID}
	selectedRoot := root
	if selectedRoot == "" {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		recent, ok, recentErr := store.mostRecentFolder(ctx)
		cancel()
		if recentErr != nil {
			_ = store.Close()
			return nil, recentErr
		}
		if ok {
			selectedRoot = recent.Path
		}
	}
	if selectedRoot != "" {
		if err := server.configureRoot(selectedRoot); err != nil {
			_ = store.Close()
			return nil, err
		}
	}
	return server, nil
}

func (s *Server) Close() error {
	s.closeOnce.Do(func() {
		s.mu.RLock()
		jobs := s.jobs
		store := s.store
		s.mu.RUnlock()
		if jobs != nil {
			s.closeErr = errors.Join(s.closeErr, jobs.shutdown())
		}
		if store != nil {
			s.closeErr = errors.Join(s.closeErr, store.Close())
		}
	})
	return s.closeErr
}

func (s *Server) Root() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.fs == nil {
		return ""
	}
	return s.fs.root
}

// current snapshots the active sandbox and job manager. Handlers must use it
// instead of holding s.mu for the length of a request: streaming a video,
// generating a thumbnail, or scanning a library can take minutes, and a media
// root change waiting on the write lock would otherwise stall every request.
func (s *Server) current() (*sandbox, *jobManager) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.fs, s.jobs
}

func (s *Server) currentJobs() (*jobManager, bool) {
	_, jobs := s.current()
	return jobs, jobs != nil
}

func (s *Server) Routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/health", s.handleHealth)
	mux.HandleFunc("POST /api/root", s.handleSetRoot)
	mux.HandleFunc("GET /api/recent-folders", s.handleRecentFolders)
	mux.HandleFunc("GET /api/saved-filters", s.handleSavedFilters)
	mux.HandleFunc("POST /api/saved-filters", s.handleSaveFilter)
	mux.HandleFunc("DELETE /api/saved-filters/{id}", s.handleDeleteFilter)
	mux.HandleFunc("GET /api/settings/cleanup", s.handleCleanupSettings)
	mux.HandleFunc("PUT /api/settings/cleanup", s.handleUpdateCleanupSettings)
	mux.HandleFunc("DELETE /api/recovery", s.handleEmptyRecovery)
	mux.HandleFunc("POST /api/folders/pick", s.handlePickFolder)
	mux.HandleFunc("GET /api/folders", s.handleFolders)
	mux.HandleFunc("POST /api/scan", s.handleScan)
	mux.HandleFunc("POST /api/estimates", s.handleEstimate)
	mux.HandleFunc("GET /api/thumbnail", s.handleThumbnail)
	mux.HandleFunc("GET /api/media", s.handleMedia)
	mux.HandleFunc("GET /api/media-info", s.handleMediaInfo)
	mux.HandleFunc("GET /api/jobs", s.handleListJobs)
	mux.HandleFunc("POST /api/jobs", s.handleCreateJob)
	mux.HandleFunc("GET /api/jobs/{id}", s.handleGetJob)
	mux.HandleFunc("DELETE /api/jobs/{id}", s.handleClearJob)
	mux.HandleFunc("POST /api/jobs/{id}/pause", s.handlePauseJob)
	mux.HandleFunc("POST /api/jobs/{id}/resume", s.handleResumeJob)
	mux.HandleFunc("POST /api/jobs/{id}/cancel", s.handleCancelJob)
	mux.HandleFunc("POST /api/jobs/{id}/retry", s.handleRetryJob)
	mux.HandleFunc("POST /api/jobs/{id}/reorder", s.handleReorderJob)
	mux.HandleFunc("POST /api/jobs/{id}/concurrency", s.handleJobConcurrency)
	mux.HandleFunc("POST /api/reviews/keep-both", s.handleKeepBoth)
	mux.HandleFunc("POST /api/reviews/delete-original", s.handleDeleteOriginal)
	mux.HandleFunc("POST /api/reviews/reject", s.handleRejectCompressed)
	mux.HandleFunc("POST /api/reviews/undo", s.handleUndoReview)
	mux.Handle("/", ui.Handler())
	return requestLog(recoverer(mux))
}

func (s *Server) handleHealth(w http.ResponseWriter, _ *http.Request) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	writeJSON(w, http.StatusOK, s.healthPayload())
}

func (s *Server) handleCleanupSettings(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	settings, err := s.store.cleanupSettings(ctx)
	if err != nil {
		writeAPIError(w, http.StatusInternalServerError, err)
		return
	}
	recovery := RecoveryStatus{}
	if jobs, ok := s.currentJobs(); ok {
		recovery = jobs.recoveryStatus()
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"mode":     settings.Mode,
		"recovery": recovery,
	})
}

func (s *Server) handleUpdateCleanupSettings(w http.ResponseWriter, r *http.Request) {
	var settings CleanupSettings
	if err := decodeJSON(w, r, &settings); err != nil {
		writeAPIError(w, http.StatusBadRequest, err)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	if err := s.store.setCleanupSettings(ctx, settings); err != nil {
		writeAPIError(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, settings)
}

func (s *Server) handleEmptyRecovery(w http.ResponseWriter, _ *http.Request) {
	jobs, ok := s.currentJobs()
	if !ok {
		writeAPIError(w, http.StatusPreconditionRequired, errors.New("choose a media folder first"))
		return
	}
	result, err := jobs.emptyRecoveryFolder()
	if err != nil {
		writeAPIError(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, result)
}

func (s *Server) handleSavedFilters(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	filters, err := s.store.savedFilters(ctx)
	if err != nil {
		writeAPIError(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"filters": filters})
}

func (s *Server) handleSaveFilter(w http.ResponseWriter, r *http.Request) {
	var request struct {
		Name    string          `json:"name"`
		Filters json.RawMessage `json:"filters"`
	}
	if err := decodeJSON(w, r, &request); err != nil {
		writeAPIError(w, http.StatusBadRequest, err)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	filter, err := s.store.saveFilter(ctx, request.Name, request.Filters)
	if err != nil {
		writeAPIError(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, filter)
}

func (s *Server) handleDeleteFilter(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeAPIError(w, http.StatusBadRequest, errors.New("invalid saved filter id"))
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	if err := s.store.deleteFilter(ctx, id); err != nil {
		status := http.StatusInternalServerError
		if strings.Contains(err.Error(), "not found") {
			status = http.StatusNotFound
		}
		writeAPIError(w, status, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"deleted": true})
}

func (s *Server) handleRecentFolders(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	folders, err := s.store.recentFolders(ctx)
	if err != nil {
		writeAPIError(w, http.StatusInternalServerError, err)
		return
	}
	s.mu.RLock()
	activeRoot := ""
	if s.fs != nil {
		activeRoot = s.fs.root
	}
	s.mu.RUnlock()
	for index := range folders {
		folders[index].Active = folders[index].Path == activeRoot
	}
	writeJSON(w, http.StatusOK, map[string]any{"folders": folders})
}

func (s *Server) handleEstimate(w http.ResponseWriter, r *http.Request) {
	var request EstimateRequest
	if err := decodeJSON(w, r, &request); err != nil {
		writeAPIError(w, http.StatusBadRequest, err)
		return
	}
	estimate, err := s.estimateCompression(r.Context(), request)
	if err != nil {
		writeAPIError(w, http.StatusUnprocessableEntity, err)
		return
	}
	writeJSON(w, http.StatusOK, estimate)
}

func (s *Server) handleFolders(w http.ResponseWriter, r *http.Request) {
	fs, _ := s.current()
	if fs == nil {
		writeAPIError(w, http.StatusPreconditionRequired, errors.New("choose a media folder first"))
		return
	}
	folders, path, err := listFolders(fs, r.URL.Query().Get("path"))
	if err != nil {
		writeAPIError(w, http.StatusBadRequest, err)
		return
	}
	parent := "."
	if path != "." {
		parent = filepath.ToSlash(filepath.Dir(path))
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"path":    path,
		"parent":  parent,
		"folders": folders,
	})
}

func (s *Server) handleScan(w http.ResponseWriter, r *http.Request) {
	var request struct {
		Path      string `json:"path"`
		Recursive bool   `json:"recursive"`
	}
	if err := decodeJSON(w, r, &request); err != nil {
		writeAPIError(w, http.StatusBadRequest, err)
		return
	}
	fs, _ := s.current()
	if fs == nil {
		writeAPIError(w, http.StatusPreconditionRequired, errors.New("choose a media folder first"))
		return
	}
	scannedRoot := fs.root
	result, err := s.scan(r.Context(), fs, request.Path, request.Recursive)
	if err != nil {
		writeAPIError(w, http.StatusBadRequest, err)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	folder, folderErr := s.store.folderByPath(ctx, scannedRoot)
	cancel()
	if folderErr != nil {
		writeAPIError(w, http.StatusInternalServerError, folderErr)
		return
	}
	s.mu.Lock()
	if s.fs != nil && s.fs.root == scannedRoot {
		s.activeFolder = folder
	}
	s.mu.Unlock()
	writeJSON(w, http.StatusOK, result)
}

func (s *Server) handleThumbnail(w http.ResponseWriter, r *http.Request) {
	fs, _ := s.current()
	if fs == nil {
		writeAPIError(w, http.StatusPreconditionRequired, errors.New("choose a media folder first"))
		return
	}
	relative := r.URL.Query().Get("path")
	abs, info, err := fs.isRegular(relative)
	if err != nil {
		writeAPIError(w, http.StatusBadRequest, err)
		return
	}
	hash := sha256.Sum256([]byte(abs + "\x00" + strconv.FormatInt(info.Size(), 10) + "\x00" + info.ModTime().UTC().String()))
	target := filepath.Join(s.thumbDir, hex.EncodeToString(hash[:])+".jpg")
	if _, err := os.Stat(target); errors.Is(err, os.ErrNotExist) {
		ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
		defer cancel()
		if err := renderThumbnail(ctx, abs, target); err != nil {
			writeAPIError(w, http.StatusUnprocessableEntity, err)
			return
		}
	}
	w.Header().Set("Cache-Control", "private, max-age=86400")
	http.ServeFile(w, r, target)
}

// renderThumbnail writes the JPEG through a private temporary file so parallel
// requests for the same video cannot serve a half-written frame.
func renderThumbnail(ctx context.Context, source, target string) error {
	scratch, err := os.CreateTemp(filepath.Dir(target), ".thumb-*.jpg")
	if err != nil {
		return fmt.Errorf("create thumbnail workspace: %w", err)
	}
	scratchName := scratch.Name()
	scratch.Close()
	defer os.Remove(scratchName)

	// Seek a second in for a representative frame, but fall back to the first
	// frame so clips shorter than a second still get a thumbnail.
	var lastOutput string
	for _, seek := range []string{"1", "0"} {
		cmd := exec.CommandContext(
			ctx,
			"ffmpeg",
			"-hide_banner", "-loglevel", "error", "-nostdin",
			"-ss", seek, "-i", source,
			"-frames:v", "1",
			"-vf", "scale=480:-2",
			"-q:v", "4",
			"-y", scratchName,
		)
		output, err := cmd.CombinedOutput()
		lastOutput = strings.TrimSpace(string(output))
		if err != nil {
			continue
		}
		if info, statErr := os.Stat(scratchName); statErr == nil && info.Size() > 0 {
			if err := os.Rename(scratchName, target); err != nil {
				return fmt.Errorf("store thumbnail: %w", err)
			}
			return nil
		}
	}
	if lastOutput == "" {
		lastOutput = "FFmpeg produced no frame"
	}
	return fmt.Errorf("generate thumbnail: %s", lastOutput)
}

func (s *Server) handleMediaInfo(w http.ResponseWriter, r *http.Request) {
	fs, _ := s.current()
	if fs == nil {
		writeAPIError(w, http.StatusPreconditionRequired, errors.New("choose a media folder first"))
		return
	}
	abs, _, err := fs.isRegular(r.URL.Query().Get("path"))
	if err != nil {
		writeAPIError(w, http.StatusBadRequest, err)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	info, err := probeMediaInfo(ctx, abs)
	if err != nil {
		writeAPIError(w, http.StatusUnprocessableEntity, err)
		return
	}
	writeJSON(w, http.StatusOK, info)
}

func (s *Server) handleMedia(w http.ResponseWriter, r *http.Request) {
	fs, _ := s.current()
	if fs == nil {
		writeAPIError(w, http.StatusPreconditionRequired, errors.New("choose a media folder first"))
		return
	}
	relative := r.URL.Query().Get("path")
	abs, info, err := fs.isRegular(relative)
	if err != nil {
		writeAPIError(w, http.StatusBadRequest, err)
		return
	}
	file, err := os.Open(abs)
	if err != nil {
		writeAPIError(w, http.StatusNotFound, err)
		return
	}
	defer file.Close()
	contentType := mime.TypeByExtension(strings.ToLower(filepath.Ext(abs)))
	if contentType != "" {
		w.Header().Set("Content-Type", contentType)
	}
	w.Header().Set("Accept-Ranges", "bytes")
	http.ServeContent(w, r, info.Name(), info.ModTime(), file)
}

func (s *Server) handleCreateJob(w http.ResponseWriter, r *http.Request) {
	var request JobRequest
	if err := decodeJSON(w, r, &request); err != nil {
		writeAPIError(w, http.StatusBadRequest, err)
		return
	}
	jobs, ok := s.currentJobs()
	if !ok {
		writeAPIError(w, http.StatusPreconditionRequired, errors.New("choose a media folder first"))
		return
	}
	job, err := jobs.create(r.Context(), request)
	if err != nil {
		writeAPIError(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusAccepted, job)
}

func (s *Server) handleListJobs(w http.ResponseWriter, _ *http.Request) {
	jobs, ok := s.currentJobs()
	if !ok {
		writeJSON(w, http.StatusOK, map[string]any{"jobs": []Job{}})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"jobs": jobs.list()})
}

func (s *Server) handlePauseJob(w http.ResponseWriter, r *http.Request) {
	var request struct {
		StopAfterCurrent bool `json:"stopAfterCurrent"`
	}
	if err := decodeJSON(w, r, &request); err != nil {
		writeAPIError(w, http.StatusBadRequest, err)
		return
	}
	jobs, ok := s.currentJobs()
	if !ok {
		writeAPIError(w, http.StatusPreconditionRequired, errors.New("choose a media folder first"))
		return
	}
	job, err := jobs.pause(r.PathValue("id"), request.StopAfterCurrent)
	if err != nil {
		writeAPIError(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, job)
}

func (s *Server) handleResumeJob(w http.ResponseWriter, r *http.Request) {
	jobs, ok := s.currentJobs()
	if !ok {
		writeAPIError(w, http.StatusPreconditionRequired, errors.New("choose a media folder first"))
		return
	}
	job, err := jobs.resume(r.PathValue("id"))
	if err != nil {
		writeAPIError(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, job)
}

func (s *Server) handleCancelJob(w http.ResponseWriter, r *http.Request) {
	var request struct {
		TaskID string `json:"taskId"`
	}
	if err := decodeJSON(w, r, &request); err != nil {
		writeAPIError(w, http.StatusBadRequest, err)
		return
	}
	jobs, ok := s.currentJobs()
	if !ok {
		writeAPIError(w, http.StatusPreconditionRequired, errors.New("choose a media folder first"))
		return
	}
	job, err := jobs.cancel(r.PathValue("id"), request.TaskID)
	if err != nil {
		writeAPIError(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, job)
}

func (s *Server) handleRetryJob(w http.ResponseWriter, r *http.Request) {
	var request struct {
		TaskID string `json:"taskId"`
	}
	if err := decodeJSON(w, r, &request); err != nil {
		writeAPIError(w, http.StatusBadRequest, err)
		return
	}
	jobs, ok := s.currentJobs()
	if !ok {
		writeAPIError(w, http.StatusPreconditionRequired, errors.New("choose a media folder first"))
		return
	}
	job, err := jobs.retry(r.PathValue("id"), request.TaskID)
	if err != nil {
		writeAPIError(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, job)
}

func (s *Server) handleReorderJob(w http.ResponseWriter, r *http.Request) {
	var request struct {
		TaskID    string `json:"taskId"`
		Direction string `json:"direction"`
	}
	if err := decodeJSON(w, r, &request); err != nil {
		writeAPIError(w, http.StatusBadRequest, err)
		return
	}
	jobs, ok := s.currentJobs()
	if !ok {
		writeAPIError(w, http.StatusPreconditionRequired, errors.New("choose a media folder first"))
		return
	}
	job, err := jobs.reorder(r.PathValue("id"), request.TaskID, request.Direction)
	if err != nil {
		writeAPIError(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, job)
}

func (s *Server) handleJobConcurrency(w http.ResponseWriter, r *http.Request) {
	var request struct {
		Parallelism int `json:"parallelism"`
	}
	if err := decodeJSON(w, r, &request); err != nil {
		writeAPIError(w, http.StatusBadRequest, err)
		return
	}
	jobs, ok := s.currentJobs()
	if !ok {
		writeAPIError(w, http.StatusPreconditionRequired, errors.New("choose a media folder first"))
		return
	}
	job, err := jobs.setParallelism(r.PathValue("id"), request.Parallelism)
	if err != nil {
		writeAPIError(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, job)
}

func (s *Server) handleClearJob(w http.ResponseWriter, r *http.Request) {
	jobs, ok := s.currentJobs()
	if !ok {
		writeAPIError(w, http.StatusPreconditionRequired, errors.New("choose a media folder first"))
		return
	}
	if err := jobs.clear(r.PathValue("id")); err != nil {
		writeAPIError(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"cleared": true})
}

func (s *Server) handleGetJob(w http.ResponseWriter, r *http.Request) {
	jobs, ok := s.currentJobs()
	if !ok {
		writeAPIError(w, http.StatusNotFound, errors.New("job not found"))
		return
	}
	job, ok := jobs.get(r.PathValue("id"))
	if !ok {
		writeAPIError(w, http.StatusNotFound, errors.New("job not found"))
		return
	}
	writeJSON(w, http.StatusOK, job)
}

func (s *Server) handleDeleteOriginal(w http.ResponseWriter, r *http.Request) {
	var request struct {
		JobID       string `json:"jobId"`
		TaskID      string `json:"taskId"`
		CleanupMode string `json:"cleanupMode"`
		Confirm     bool   `json:"confirm"`
	}
	if err := decodeJSON(w, r, &request); err != nil {
		writeAPIError(w, http.StatusBadRequest, err)
		return
	}
	if !request.Confirm {
		writeAPIError(w, http.StatusBadRequest, errors.New("explicit confirmation is required"))
		return
	}
	jobs, ok := s.currentJobs()
	if !ok {
		writeAPIError(w, http.StatusNotFound, errors.New("job not found"))
		return
	}
	task, err := jobs.deleteOriginal(request.JobID, request.TaskID, request.CleanupMode)
	if err != nil {
		writeAPIError(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, task)
}

func (s *Server) handleKeepBoth(w http.ResponseWriter, r *http.Request) {
	var request struct {
		JobID  string `json:"jobId"`
		TaskID string `json:"taskId"`
	}
	if err := decodeJSON(w, r, &request); err != nil {
		writeAPIError(w, http.StatusBadRequest, err)
		return
	}
	jobs, ok := s.currentJobs()
	if !ok {
		writeAPIError(w, http.StatusNotFound, errors.New("job not found"))
		return
	}
	task, err := jobs.keepBoth(request.JobID, request.TaskID)
	if err != nil {
		writeAPIError(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, task)
}

func (s *Server) handleRejectCompressed(w http.ResponseWriter, r *http.Request) {
	var request struct {
		JobID       string `json:"jobId"`
		TaskID      string `json:"taskId"`
		CleanupMode string `json:"cleanupMode"`
		Confirm     bool   `json:"confirm"`
	}
	if err := decodeJSON(w, r, &request); err != nil {
		writeAPIError(w, http.StatusBadRequest, err)
		return
	}
	if !request.Confirm {
		writeAPIError(w, http.StatusBadRequest, errors.New("explicit confirmation is required"))
		return
	}
	jobs, ok := s.currentJobs()
	if !ok {
		writeAPIError(w, http.StatusNotFound, errors.New("job not found"))
		return
	}
	task, err := jobs.rejectCompressed(request.JobID, request.TaskID, request.CleanupMode)
	if err != nil {
		writeAPIError(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, task)
}

func (s *Server) handleUndoReview(w http.ResponseWriter, r *http.Request) {
	var request struct {
		JobID  string `json:"jobId"`
		TaskID string `json:"taskId"`
	}
	if err := decodeJSON(w, r, &request); err != nil {
		writeAPIError(w, http.StatusBadRequest, err)
		return
	}
	jobs, ok := s.currentJobs()
	if !ok {
		writeAPIError(w, http.StatusNotFound, errors.New("job not found"))
		return
	}
	task, err := jobs.undoReview(request.JobID, request.TaskID)
	if err != nil {
		writeAPIError(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, task)
}

func (s *Server) healthPayload() map[string]any {
	payload := map[string]any{
		"ok":           true,
		"rootSelected": s.fs != nil,
		"rootName":     "",
		"root":         "",
		"roots":        []LibraryRoot{},
		"ffmpeg":       true,
		"encoders":     s.encoders,
		"scanPath":     ".",
		"recursive":    true,
	}
	if s.fs != nil {
		payload["rootName"] = s.fs.name()
		payload["root"] = s.fs.root
		payload["roots"] = s.fs.roots()
		payload["scanPath"] = s.activeFolder.ScanPath
		payload["recursive"] = s.activeFolder.Recursive
	}
	return payload
}

func decodeJSON(w http.ResponseWriter, r *http.Request, destination any) error {
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(destination); err != nil {
		return fmt.Errorf("invalid request: %w", err)
	}
	if err := decoder.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return errors.New("request must contain one JSON object")
	}
	return nil
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func writeAPIError(w http.ResponseWriter, status int, err error) {
	writeJSON(w, status, map[string]string{"error": err.Error()})
}

func recoverer(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if recovered := recover(); recovered != nil {
				writeAPIError(w, http.StatusInternalServerError, fmt.Errorf("internal error: %v", recovered))
			}
		}()
		next.ServeHTTP(w, r)
	})
}

func requestLog(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		started := time.Now()
		next.ServeHTTP(w, r)
		if strings.HasPrefix(r.URL.Path, "/api/") {
			fmt.Printf("%s %s %s\n", r.Method, r.URL.Path, time.Since(started).Round(time.Millisecond))
		}
	})
}
