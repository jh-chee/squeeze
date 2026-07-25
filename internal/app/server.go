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
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/local/vidcompressor/internal/ui"
)

type Server struct {
	mu          sync.RWMutex
	fs          *sandbox
	jobs        *jobManager
	thumbDir    string
	encoders    []EncoderCapability
	encoderByID map[string]EncoderCapability
}

func New(root string) (*Server, error) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		return nil, errors.New("ffmpeg was not found in PATH")
	}
	if _, err := exec.LookPath("ffprobe"); err != nil {
		return nil, errors.New("ffprobe was not found in PATH")
	}
	encoders, encoderByID, err := discoverEncoders()
	if err != nil {
		return nil, err
	}
	thumbDir := filepath.Join(os.TempDir(), "squeeze-thumbnails")
	if err := os.MkdirAll(thumbDir, 0o755); err != nil {
		return nil, fmt.Errorf("create thumbnail cache: %w", err)
	}
	server := &Server{thumbDir: thumbDir, encoders: encoders, encoderByID: encoderByID}
	if root != "" {
		fs, err := newSandbox(root)
		if err != nil {
			return nil, err
		}
		server.fs = fs
		server.jobs = newJobManager(fs, server.encoderByID)
	}
	return server, nil
}

func (s *Server) Routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/health", s.handleHealth)
	mux.HandleFunc("POST /api/root", s.handleSetRoot)
	mux.HandleFunc("POST /api/folders/pick", s.handlePickFolder)
	mux.HandleFunc("GET /api/folders", s.handleFolders)
	mux.HandleFunc("POST /api/scan", s.handleScan)
	mux.HandleFunc("GET /api/thumbnail", s.handleThumbnail)
	mux.HandleFunc("GET /api/media", s.handleMedia)
	mux.HandleFunc("GET /api/jobs", s.handleListJobs)
	mux.HandleFunc("POST /api/jobs", s.handleCreateJob)
	mux.HandleFunc("GET /api/jobs/{id}", s.handleGetJob)
	mux.HandleFunc("POST /api/reviews/keep-both", s.handleKeepBoth)
	mux.HandleFunc("POST /api/reviews/delete-original", s.handleDeleteOriginal)
	mux.HandleFunc("POST /api/reviews/reject", s.handleRejectCompressed)
	mux.Handle("/", ui.Handler())
	return requestLog(recoverer(mux))
}

func (s *Server) handleHealth(w http.ResponseWriter, _ *http.Request) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	writeJSON(w, http.StatusOK, s.healthPayload())
}

func (s *Server) handleFolders(w http.ResponseWriter, r *http.Request) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.fs == nil {
		writeAPIError(w, http.StatusPreconditionRequired, errors.New("choose a media folder first"))
		return
	}
	folders, path, err := s.listFolders(r.URL.Query().Get("path"))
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
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.fs == nil {
		writeAPIError(w, http.StatusPreconditionRequired, errors.New("choose a media folder first"))
		return
	}
	result, err := s.scan(r.Context(), request.Path, request.Recursive)
	if err != nil {
		writeAPIError(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, result)
}

func (s *Server) handleThumbnail(w http.ResponseWriter, r *http.Request) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.fs == nil {
		writeAPIError(w, http.StatusPreconditionRequired, errors.New("choose a media folder first"))
		return
	}
	relative := r.URL.Query().Get("path")
	abs, info, err := s.fs.isRegular(relative)
	if err != nil {
		writeAPIError(w, http.StatusBadRequest, err)
		return
	}
	hash := sha256.Sum256([]byte(abs + "\x00" + strconv.FormatInt(info.Size(), 10) + "\x00" + info.ModTime().UTC().String()))
	target := filepath.Join(s.thumbDir, hex.EncodeToString(hash[:])+".jpg")
	if _, err := os.Stat(target); errors.Is(err, os.ErrNotExist) {
		ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
		defer cancel()
		cmd := exec.CommandContext(
			ctx,
			"ffmpeg",
			"-hide_banner", "-loglevel", "error", "-nostdin",
			"-ss", "1", "-i", abs,
			"-frames:v", "1",
			"-vf", "scale=480:-2",
			"-q:v", "4",
			"-y", target,
		)
		if output, err := cmd.CombinedOutput(); err != nil {
			writeAPIError(w, http.StatusUnprocessableEntity, fmt.Errorf("generate thumbnail: %s", strings.TrimSpace(string(output))))
			return
		}
	}
	w.Header().Set("Cache-Control", "private, max-age=86400")
	http.ServeFile(w, r, target)
}

func (s *Server) handleMedia(w http.ResponseWriter, r *http.Request) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.fs == nil {
		writeAPIError(w, http.StatusPreconditionRequired, errors.New("choose a media folder first"))
		return
	}
	relative := r.URL.Query().Get("path")
	abs, info, err := s.fs.isRegular(relative)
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
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.jobs == nil {
		writeAPIError(w, http.StatusPreconditionRequired, errors.New("choose a media folder first"))
		return
	}
	job, err := s.jobs.create(r.Context(), request)
	if err != nil {
		writeAPIError(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusAccepted, job)
}

func (s *Server) handleListJobs(w http.ResponseWriter, _ *http.Request) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.jobs == nil {
		writeJSON(w, http.StatusOK, map[string]any{"jobs": []Job{}})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"jobs": s.jobs.list()})
}

func (s *Server) handleGetJob(w http.ResponseWriter, r *http.Request) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.jobs == nil {
		writeAPIError(w, http.StatusNotFound, errors.New("job not found"))
		return
	}
	job, ok := s.jobs.get(r.PathValue("id"))
	if !ok {
		writeAPIError(w, http.StatusNotFound, errors.New("job not found"))
		return
	}
	writeJSON(w, http.StatusOK, job)
}

func (s *Server) handleDeleteOriginal(w http.ResponseWriter, r *http.Request) {
	var request struct {
		JobID   string `json:"jobId"`
		TaskID  string `json:"taskId"`
		Confirm bool   `json:"confirm"`
	}
	if err := decodeJSON(w, r, &request); err != nil {
		writeAPIError(w, http.StatusBadRequest, err)
		return
	}
	if !request.Confirm {
		writeAPIError(w, http.StatusBadRequest, errors.New("explicit confirmation is required"))
		return
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.jobs == nil {
		writeAPIError(w, http.StatusNotFound, errors.New("job not found"))
		return
	}
	task, err := s.jobs.deleteOriginal(request.JobID, request.TaskID)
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
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.jobs == nil {
		writeAPIError(w, http.StatusNotFound, errors.New("job not found"))
		return
	}
	task, err := s.jobs.keepBoth(request.JobID, request.TaskID)
	if err != nil {
		writeAPIError(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, task)
}

func (s *Server) handleRejectCompressed(w http.ResponseWriter, r *http.Request) {
	var request struct {
		JobID   string `json:"jobId"`
		TaskID  string `json:"taskId"`
		Confirm bool   `json:"confirm"`
	}
	if err := decodeJSON(w, r, &request); err != nil {
		writeAPIError(w, http.StatusBadRequest, err)
		return
	}
	if !request.Confirm {
		writeAPIError(w, http.StatusBadRequest, errors.New("explicit confirmation is required"))
		return
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.jobs == nil {
		writeAPIError(w, http.StatusNotFound, errors.New("job not found"))
		return
	}
	task, err := s.jobs.rejectCompressed(request.JobID, request.TaskID)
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
		"ffmpeg":       true,
		"encoders":     s.encoders,
	}
	if s.fs != nil {
		payload["rootName"] = filepath.Base(s.fs.root)
		payload["root"] = s.fs.root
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
