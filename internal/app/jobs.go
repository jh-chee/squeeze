package app

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

type CompressionSettings struct {
	CRF          int    `json:"crf"`
	VideoEncoder string `json:"videoEncoder"`
	Preset       string `json:"preset"`
	MaxHeight    int    `json:"maxHeight"`
	Audio        string `json:"audio"`
	AudioBitrate int    `json:"audioBitrate"`
	Container    string `json:"container"`
	Postfix      string `json:"postfix"`
	Mode         string `json:"mode"`
	Parallelism  int    `json:"parallelism"`
}

type Task struct {
	ID              string     `json:"id"`
	InputPath       string     `json:"inputPath"`
	OutputPath      string     `json:"outputPath"`
	Name            string     `json:"name"`
	State           string     `json:"state"`
	Progress        float64    `json:"progress"`
	Speed           string     `json:"speed,omitempty"`
	Duration        float64    `json:"duration"`
	InputBytes      int64      `json:"inputBytes"`
	OutputBytes     int64      `json:"outputBytes"`
	SavedBytes      int64      `json:"savedBytes"`
	SavedPercent    float64    `json:"savedPercent"`
	Error           string     `json:"error,omitempty"`
	StartedAt       *time.Time `json:"startedAt,omitempty"`
	FinishedAt      *time.Time `json:"finishedAt,omitempty"`
	OriginalDeleted bool       `json:"originalDeleted"`
	Rejected        bool       `json:"rejected"`
	ReviewDecision  string     `json:"reviewDecision,omitempty"`
	ReviewedAt      *time.Time `json:"reviewedAt,omitempty"`
	TrashRecordID   int64      `json:"trashRecordId,omitempty"`
	RecycledPath    string     `json:"recycledPath,omitempty"`
	UndoAvailable   bool       `json:"undoAvailable"`
	CleanupMode     string     `json:"cleanupMode,omitempty"`
	OutputGrew      bool       `json:"outputGrew,omitempty"`
}

type Job struct {
	ID               string              `json:"id"`
	Status           string              `json:"status"`
	CreatedAt        time.Time           `json:"createdAt"`
	FinishedAt       *time.Time          `json:"finishedAt,omitempty"`
	Settings         CompressionSettings `json:"settings"`
	Tasks            []Task              `json:"tasks"`
	TotalInputBytes  int64               `json:"totalInputBytes"`
	TotalOutputBytes int64               `json:"totalOutputBytes"`
	SavedBytes       int64               `json:"savedBytes"`
	SavedPercent     float64             `json:"savedPercent"`
	Paused           bool                `json:"paused"`
	StopAfterCurrent bool                `json:"stopAfterCurrent"`
}

type JobRequest struct {
	Paths    []string            `json:"paths"`
	Settings CompressionSettings `json:"settings"`
}

type jobManager struct {
	mu              sync.RWMutex
	fs              *sandbox
	store           *libraryStore
	root            string
	jobs            map[string]*Job
	encoders        map[string]EncoderCapability
	cond            *sync.Cond
	cancels         map[string]context.CancelFunc
	runners         map[string]bool
	cancelRequested map[string]bool
	wg              sync.WaitGroup
	closing         bool
}

func newJobManager(fs *sandbox, encoders map[string]EncoderCapability, store *libraryStore) (*jobManager, error) {
	manager := &jobManager{
		fs:              fs,
		store:           store,
		root:            fs.root,
		jobs:            make(map[string]*Job),
		encoders:        encoders,
		cancels:         make(map[string]context.CancelFunc),
		runners:         make(map[string]bool),
		cancelRequested: make(map[string]bool),
	}
	manager.cond = sync.NewCond(&manager.mu)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	saved, err := store.loadJobs(ctx)
	if err != nil {
		return nil, err
	}
	library := savedLibraries(fs)
	for _, item := range saved {
		job := item.Job
		if from := library(item.Root); from == nil || from != fs && !convertJobPaths(&job, from, fs) {
			continue
		}
		recovered := false
		if job.Status == "queued" || job.Status == "running" || job.Status == "paused" {
			job.Status = "interrupted"
			job.Paused = true
			job.StopAfterCurrent = false
			recovered = true
		}
		for taskIndex := range job.Tasks {
			task := &job.Tasks[taskIndex]
			if task.State == "running" {
				now := time.Now()
				task.State = "interrupted"
				task.Error = "Squeeze stopped before this encode completed"
				task.FinishedAt = &now
				recovered = true
			}
		}
		manager.jobs[job.ID] = &job
		if recovered {
			if err := store.saveJob(ctx, fs.root, job); err != nil {
				return nil, err
			}
		}
	}
	return manager, nil
}

// convertJobPaths rewrites the file paths of a job saved under another library
// into paths of the library to. It reports false when a path is outside to.
func convertJobPaths(job *Job, from, to *sandbox) bool {
	for index := range job.Tasks {
		task := &job.Tasks[index]
		for _, path := range []*string{&task.InputPath, &task.OutputPath, &task.RecycledPath} {
			if *path == "" {
				continue
			}
			converted, ok := to.convertLibraryPath(from, *path)
			if !ok {
				return false
			}
			*path = converted
		}
	}
	return true
}

func (m *jobManager) validateSettings(settings *CompressionSettings) error {
	if settings.VideoEncoder == "" {
		settings.VideoEncoder = "libx264"
	}
	if _, ok := m.encoders[settings.VideoEncoder]; !ok {
		return fmt.Errorf("video encoder %q is not supported by this FFmpeg installation", settings.VideoEncoder)
	}
	if settings.CRF < 0 || settings.CRF > 51 {
		return errors.New("CRF must be between 0 and 51")
	}
	allowedPresets := map[string]bool{
		"ultrafast": true, "superfast": true, "veryfast": true, "faster": true,
		"fast": true, "medium": true, "slow": true, "slower": true, "veryslow": true,
	}
	if !allowedPresets[settings.Preset] {
		return errors.New("unsupported x264 preset")
	}
	if settings.MaxHeight != 0 && settings.MaxHeight != 480 && settings.MaxHeight != 720 && settings.MaxHeight != 1080 && settings.MaxHeight != 1440 && settings.MaxHeight != 2160 {
		return errors.New("unsupported maximum height")
	}
	if settings.Audio != "aac" && settings.Audio != "copy" && settings.Audio != "none" {
		return errors.New("audio must be aac, copy, or none")
	}
	if settings.Audio == "aac" && (settings.AudioBitrate < 48 || settings.AudioBitrate > 512) {
		return errors.New("AAC bitrate must be between 48 and 512 kbps")
	}
	if settings.Container != "mp4" && settings.Container != "mkv" {
		return errors.New("container must be mp4 or mkv")
	}
	if settings.Postfix == "" || strings.ContainsAny(settings.Postfix, `/\`) || strings.Contains(settings.Postfix, "..") {
		return errors.New("postfix must be a non-empty filename suffix")
	}
	if settings.Mode != "sequential" && settings.Mode != "parallel" {
		return errors.New("mode must be sequential or parallel")
	}
	if settings.Mode == "sequential" {
		settings.Parallelism = 1
	}
	if settings.Parallelism < 1 || settings.Parallelism > 8 {
		return errors.New("parallelism must be between 1 and 8")
	}
	return nil
}

func (m *jobManager) create(_ context.Context, request JobRequest) (Job, error) {
	m.mu.RLock()
	closing := m.closing
	m.mu.RUnlock()
	if closing {
		return Job{}, errors.New("Squeeze is shutting down")
	}
	if len(request.Paths) == 0 {
		return Job{}, errors.New("select at least one video")
	}
	if len(request.Paths) > 500 {
		return Job{}, errors.New("a batch is limited to 500 videos")
	}
	if err := m.validateSettings(&request.Settings); err != nil {
		return Job{}, err
	}

	job := &Job{
		ID:        randomID(),
		Status:    "queued",
		CreatedAt: time.Now(),
		Settings:  request.Settings,
		Tasks:     make([]Task, 0, len(request.Paths)),
	}
	seen := make(map[string]bool)
	outputs := make(map[string]string)
	for _, inputPath := range request.Paths {
		abs, clean, err := m.fs.resolve(inputPath)
		if err != nil {
			return Job{}, fmt.Errorf("%s: %w", inputPath, err)
		}
		if seen[clean] {
			continue
		}
		seen[clean] = true
		info, err := os.Stat(abs)
		if err != nil || !info.Mode().IsRegular() {
			return Job{}, fmt.Errorf("%s is not a regular file", clean)
		}
		outputPath := buildOutputPath(clean, request.Settings.Postfix, request.Settings.Container)
		outputAbs, outputClean, err := m.fs.outputPath(outputPath)
		if err != nil {
			return Job{}, fmt.Errorf("output for %s: %w", clean, err)
		}
		if other, taken := outputs[strings.ToLower(outputClean)]; taken {
			return Job{}, fmt.Errorf("%s and %s would both be saved as %s", other, clean, outputClean)
		}
		outputs[strings.ToLower(outputClean)] = clean
		if _, statErr := os.Stat(outputAbs); statErr == nil {
			return Job{}, fmt.Errorf("%s already exists. Review or remove it first.", outputClean)
		} else if !errors.Is(statErr, os.ErrNotExist) {
			return Job{}, fmt.Errorf("inspect output %s: %w", outputClean, statErr)
		}
		job.Tasks = append(job.Tasks, Task{
			ID:         randomID(),
			InputPath:  clean,
			OutputPath: outputClean,
			Name:       filepath.Base(clean),
			State:      "queued",
			InputBytes: info.Size(),
		})
		job.TotalInputBytes += info.Size()
	}
	if len(job.Tasks) == 0 {
		return Job{}, errors.New("the selection contained no unique videos")
	}
	// Outputs land next to their inputs, so each media folder needs room for
	// its own share of the batch.
	inputBytesByFolder := make(map[string]int64)
	for _, task := range job.Tasks {
		folder, _, err := m.fs.split(task.InputPath)
		if err != nil {
			return Job{}, err
		}
		inputBytesByFolder[folder.root] += task.InputBytes
	}
	const freeSpaceHeadroom = uint64(1 << 30)
	for folderRoot, inputBytes := range inputBytesByFolder {
		available, err := availableDiskBytes(folderRoot)
		if err != nil {
			return Job{}, fmt.Errorf("check available disk space: %w", err)
		}
		required := uint64(inputBytes) + freeSpaceHeadroom
		if available < required {
			return Job{}, fmt.Errorf(
				"not enough free space in %s: %s available, %s required including 1 GB headroom",
				folderRoot,
				formatByteCount(available),
				formatByteCount(required),
			)
		}
	}

	m.mu.Lock()
	for _, other := range m.jobs {
		for _, task := range other.Tasks {
			if (task.State == "queued" || task.State == "running") && outputs[strings.ToLower(task.OutputPath)] != "" {
				m.mu.Unlock()
				return Job{}, fmt.Errorf("%s is already the output of a queued video", task.OutputPath)
			}
		}
	}
	m.jobs[job.ID] = job
	snapshot := cloneJob(job)
	m.mu.Unlock()
	if err := m.persist(snapshot); err != nil {
		m.mu.Lock()
		delete(m.jobs, job.ID)
		m.mu.Unlock()
		return Job{}, err
	}
	m.startRunner(job.ID)
	return snapshot, nil
}

func formatByteCount(bytes uint64) string {
	const gigabyte = uint64(1_000_000_000)
	const megabyte = uint64(1_000_000)
	if bytes >= gigabyte {
		return fmt.Sprintf("%.1f GB", float64(bytes)/float64(gigabyte))
	}
	return fmt.Sprintf("%.0f MB", float64(bytes)/float64(megabyte))
}

func buildOutputPath(input, postfix, container string) string {
	ext := filepath.Ext(input)
	base := strings.TrimSuffix(input, ext)
	return filepath.ToSlash(base + postfix + "." + container)
}

func (m *jobManager) startRunner(jobID string) {
	m.mu.Lock()
	if m.closing {
		m.mu.Unlock()
		return
	}
	m.wg.Add(1)
	m.mu.Unlock()
	go func() {
		defer m.wg.Done()
		m.run(jobID)
	}()
}

func (m *jobManager) run(jobID string) {
	m.mu.Lock()
	if m.runners[jobID] {
		m.mu.Unlock()
		return
	}
	job, ok := m.jobs[jobID]
	if !ok {
		m.mu.Unlock()
		return
	}
	m.runners[jobID] = true
	snapshot := cloneJob(job)
	m.mu.Unlock()
	_ = m.persistTracked(snapshot)

	for {
		m.mu.Lock()
		job, ok = m.jobs[jobID]
		if !ok {
			delete(m.runners, jobID)
			m.mu.Unlock()
			return
		}
		if m.closing {
			delete(m.runners, jobID)
			m.mu.Unlock()
			return
		}
		running := 0
		queuedIndex := -1
		for index := range job.Tasks {
			switch job.Tasks[index].State {
			case "running":
				running++
			case "queued":
				if queuedIndex == -1 {
					queuedIndex = index
				}
			}
		}
		if job.Status == "cancelled" {
			if running == 0 {
				delete(m.runners, jobID)
				snapshot = cloneJob(job)
				m.cond.Broadcast()
				m.mu.Unlock()
				_ = m.persistTracked(snapshot)
				return
			}
			m.cond.Wait()
			m.mu.Unlock()
			continue
		}
		if job.Paused || job.StopAfterCurrent {
			if running == 0 && job.StopAfterCurrent {
				job.StopAfterCurrent = false
				job.Paused = true
				job.Status = "paused"
				snapshot = cloneJob(job)
				m.mu.Unlock()
				_ = m.persistTracked(snapshot)
				continue
			}
			m.cond.Wait()
			m.mu.Unlock()
			continue
		}
		if queuedIndex >= 0 && m.earlierJobActive(job) {
			if running == 0 {
				job.Status = "queued"
			}
			m.cond.Wait()
			m.mu.Unlock()
			continue
		}
		if queuedIndex >= 0 && running < job.Settings.Parallelism {
			now := time.Now()
			task := &job.Tasks[queuedIndex]
			task.State = "running"
			task.Error = ""
			task.FinishedAt = nil
			task.StartedAt = &now
			job.Status = "running"
			taskContext, cancel := context.WithCancel(context.Background())
			m.cancels[task.ID] = cancel
			snapshot = cloneJob(job)
			m.wg.Add(1)
			m.mu.Unlock()
			_ = m.persistTracked(snapshot)
			go func() {
				defer m.wg.Done()
				m.runTask(taskContext, jobID, queuedIndex)
			}()
			continue
		}
		if queuedIndex == -1 && running == 0 {
			now := time.Now()
			failed := false
			interrupted := false
			cancelled := false
			for _, task := range job.Tasks {
				failed = failed || task.State == "failed"
				interrupted = interrupted || task.State == "interrupted"
				cancelled = cancelled || task.State == "cancelled"
			}
			switch {
			case interrupted:
				job.Status = "interrupted"
			case failed || cancelled:
				job.Status = "completed_with_errors"
			default:
				job.Status = "completed"
			}
			job.FinishedAt = &now
			m.recalculate(job)
			delete(m.runners, jobID)
			snapshot = cloneJob(job)
			m.cond.Broadcast()
			m.mu.Unlock()
			_ = m.persistTracked(snapshot)
			return
		}
		m.cond.Wait()
		m.mu.Unlock()
	}
}

// earlierJobActive reports whether a job queued before job still has work, so
// jobs run one after another in queue order instead of all at once. Paused,
// finished and cancelled jobs do not hold the queue. Callers must hold m.mu.
func (m *jobManager) earlierJobActive(job *Job) bool {
	for _, other := range m.jobs {
		if other.ID == job.ID || other.Paused || (other.Status != "queued" && other.Status != "running") {
			continue
		}
		if other.CreatedAt.Before(job.CreatedAt) || (other.CreatedAt.Equal(job.CreatedAt) && other.ID < job.ID) {
			return true
		}
	}
	return false
}

// trackedTask returns the job and the task at index while the job is still
// tracked. It returns nil when the job was cleared or the task disappeared, so
// callers can stop instead of dereferencing a removed entry. Callers must hold
// m.mu.
func (m *jobManager) trackedTask(jobID string, index int) (*Job, *Task) {
	job, ok := m.jobs[jobID]
	if !ok || index < 0 || index >= len(job.Tasks) {
		return nil, nil
	}
	return job, &job.Tasks[index]
}

func (m *jobManager) runTask(ctx context.Context, jobID string, index int) {
	m.mu.RLock()
	job, task := m.trackedTask(jobID, index)
	if job == nil {
		m.mu.RUnlock()
		return
	}
	settings := job.Settings
	inputPath := task.InputPath
	outputPath := task.OutputPath
	taskID := task.ID
	m.mu.RUnlock()

	inputAbs, _, err := m.fs.resolve(inputPath)
	if err != nil {
		m.failTask(jobID, index, taskID, err)
		return
	}
	inputInfo, err := os.Stat(inputAbs)
	if err != nil {
		m.failTask(jobID, index, taskID, err)
		return
	}
	probeCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	video, err := probeVideo(probeCtx, inputAbs, inputPath, inputInfo)
	media, _ := probeMediaInfo(probeCtx, inputAbs)
	cancel()
	if err != nil {
		m.failTask(jobID, index, taskID, err)
		return
	}
	duration := video.Duration
	inputBytes := inputInfo.Size()
	m.mu.Lock()
	if _, current := m.trackedTask(jobID, index); current != nil {
		current.Duration = duration
	}
	m.mu.Unlock()

	outputAbs, _, err := m.fs.outputPath(outputPath)
	if err != nil {
		m.failTask(jobID, index, taskID, err)
		return
	}
	if _, err := os.Stat(outputAbs); err == nil {
		m.failTask(jobID, index, taskID, errors.New("output appeared while job was queued; refusing to overwrite it"))
		return
	} else if !errors.Is(err, os.ErrNotExist) {
		m.failTask(jobID, index, taskID, err)
		return
	}

	args := []string{"-hide_banner", "-nostdin", "-n", "-i", inputAbs, "-map", "0:v:0", "-map", "0:a?"}
	args = appendTranscodeSettings(
		args,
		settings,
		m.encoders[settings.VideoEncoder],
		video.Height,
		fpsModeFlag(),
		keepSourceAudio(media, settings),
	)
	args = append(args, "-progress", "pipe:1", "-nostats", outputAbs)

	cmd := exec.CommandContext(ctx, "ffmpeg", args...)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		m.failTask(jobID, index, taskID, err)
		return
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		m.failTask(jobID, index, taskID, err)
		return
	}

	var progress float64
	var grewBytes int64
	scanner := bufio.NewScanner(stdout)
	for scanner.Scan() {
		key, value, ok := strings.Cut(scanner.Text(), "=")
		if !ok {
			continue
		}
		switch key {
		case "out_time_ms":
			microseconds, _ := strconv.ParseFloat(value, 64)
			if duration > 0 {
				progress = min(0.995, microseconds/(duration*1_000_000))
			}
		case "total_size":
			// Once the partial output is bigger than the source, the encode
			// cannot save space, so stop FFmpeg instead of finishing it.
			written, _ := strconv.ParseInt(value, 10, 64)
			if grewBytes == 0 && written > inputBytes {
				grewBytes = written
				_ = cmd.Process.Kill()
			}
		}
		m.mu.Lock()
		_, current := m.trackedTask(jobID, index)
		if current == nil {
			// The job was cleared; keep draining stdout so FFmpeg is not
			// blocked on a full pipe, but stop recording progress.
			m.mu.Unlock()
			continue
		}
		switch key {
		case "out_time_ms":
			current.Progress = progress
		case "speed":
			current.Speed = value
		}
		m.mu.Unlock()
	}
	waitErr := cmd.Wait()
	if grewBytes > 0 {
		_ = os.Remove(outputAbs)
		m.growTask(jobID, index, taskID, inputPath, settings, grewBytes, inputBytes, progress)
		return
	}
	if waitErr != nil {
		_ = os.Remove(outputAbs)
		message := strings.TrimSpace(stderr.String())
		if len(message) > 1200 {
			message = message[len(message)-1200:]
		}
		if errors.Is(ctx.Err(), context.Canceled) {
			m.cancelTask(jobID, index, taskID)
		} else {
			m.failTask(jobID, index, taskID, fmt.Errorf("%v: %s", waitErr, message))
		}
		return
	}
	outputInfo, err := os.Stat(outputAbs)
	if err != nil || outputInfo.Size() == 0 {
		_ = os.Remove(outputAbs)
		m.failTask(jobID, index, taskID, errors.New("FFmpeg exited without a valid output"))
		return
	}
	if outputInfo.Size() > inputBytes {
		_ = os.Remove(outputAbs)
		m.growTask(jobID, index, taskID, inputPath, settings, outputInfo.Size(), inputBytes, 1)
		return
	}

	finished := time.Now()
	m.mu.Lock()
	job, task = m.trackedTask(jobID, index)
	if job == nil {
		delete(m.cancels, taskID)
		delete(m.cancelRequested, taskID)
		m.cond.Broadcast()
		m.mu.Unlock()
		return
	}
	task.State = "completed"
	task.Progress = 1
	task.OutputBytes = outputInfo.Size()
	task.SavedBytes = task.InputBytes - task.OutputBytes
	if task.InputBytes > 0 {
		task.SavedPercent = (float64(task.SavedBytes) / float64(task.InputBytes)) * 100
	}
	task.FinishedAt = &finished
	m.recalculate(job)
	delete(m.cancels, taskID)
	snapshot := cloneJob(job)
	m.cond.Broadcast()
	m.mu.Unlock()
	_ = m.persistTracked(snapshot)
}

func appendTranscodeSettings(
	args []string,
	settings CompressionSettings,
	capability EncoderCapability,
	sourceHeight int,
	fpsFlag string,
	copyAudio bool,
) []string {
	args = append(args, videoEncoderArgs(settings, capability)...)
	args = append(args, fpsFlag, "vfr")
	if settings.MaxHeight > 0 && sourceHeight > settings.MaxHeight {
		args = append(args, "-vf", fmt.Sprintf("scale=-2:%d", settings.MaxHeight))
	}
	switch {
	case settings.Audio == "none":
		args = append(args, "-an")
	case settings.Audio == "copy" || copyAudio:
		args = append(args, "-c:a", "copy")
	default:
		args = append(args, "-c:a", "aac", "-b:a", fmt.Sprintf("%dk", settings.AudioBitrate))
	}
	if settings.Container == "mp4" {
		args = append(args, "-movflags", "+faststart")
	}
	return args
}

// keepSourceAudio reports whether every source audio stream is already AAC at
// or below the target bitrate, so a re-encode would only raise its size.
func keepSourceAudio(media MediaInfo, settings CompressionSettings) bool {
	if settings.Audio != "aac" {
		return false
	}
	found := false
	for _, stream := range media.Streams {
		if stream.Type != "audio" {
			continue
		}
		if stream.Codec != "aac" || stream.Bitrate <= 0 || stream.Bitrate > int64(settings.AudioBitrate)*1000 {
			return false
		}
		found = true
	}
	return found
}

func (m *jobManager) failTask(jobID string, index int, taskID string, err error) {
	now := time.Now()
	m.mu.Lock()
	job, task := m.trackedTask(jobID, index)
	if job == nil {
		delete(m.cancels, taskID)
		delete(m.cancelRequested, taskID)
		m.cond.Broadcast()
		m.mu.Unlock()
		return
	}
	switch {
	case m.closing:
		task.State = "interrupted"
		task.Error = "Squeeze stopped before this encode completed"
	case m.cancelRequested[taskID]:
		task.State = "cancelled"
		task.Error = ""
	default:
		task.State = "failed"
		task.Error = err.Error()
	}
	task.FinishedAt = &now
	delete(m.cancels, taskID)
	delete(m.cancelRequested, taskID)
	snapshot := cloneJob(job)
	m.cond.Broadcast()
	m.mu.Unlock()
	_ = m.persistTracked(snapshot)
}

// growTask fails a task whose output became bigger than its source and marks
// the source in the media index so the library can flag it next time.
func (m *jobManager) growTask(
	jobID string,
	index int,
	taskID string,
	inputPath string,
	settings CompressionSettings,
	outputBytes int64,
	inputBytes int64,
	progress float64,
) {
	note := fmt.Sprintf("%s quality %d made it bigger than the original", settings.VideoEncoder, settings.CRF)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	_ = m.store.markOutputGrew(ctx, m.root, inputPath, note)
	cancel()
	m.mu.Lock()
	if _, task := m.trackedTask(jobID, index); task != nil {
		task.OutputGrew = true
	}
	m.mu.Unlock()
	m.failTask(jobID, index, taskID, fmt.Errorf(
		"stopped at %.0f%%: output reached %s, bigger than the %s original with %s quality %d; partial output deleted",
		progress*100,
		formatByteCount(uint64(outputBytes)),
		formatByteCount(uint64(inputBytes)),
		settings.VideoEncoder,
		settings.CRF,
	))
}

func (m *jobManager) cancelTask(jobID string, index int, taskID string) {
	now := time.Now()
	m.mu.Lock()
	job, task := m.trackedTask(jobID, index)
	if job == nil {
		delete(m.cancels, taskID)
		delete(m.cancelRequested, taskID)
		m.cond.Broadcast()
		m.mu.Unlock()
		return
	}
	if m.closing {
		task.State = "interrupted"
		task.Error = "Squeeze stopped before this encode completed"
	} else {
		task.State = "cancelled"
		task.Error = ""
	}
	task.FinishedAt = &now
	delete(m.cancels, taskID)
	delete(m.cancelRequested, taskID)
	snapshot := cloneJob(job)
	m.cond.Broadcast()
	m.mu.Unlock()
	_ = m.persistTracked(snapshot)
}

func (m *jobManager) recalculate(job *Job) {
	var completedInput, output int64
	for _, task := range job.Tasks {
		if task.State == "completed" && !task.Rejected {
			completedInput += task.InputBytes
			output += task.OutputBytes
		}
	}
	job.TotalOutputBytes = output
	job.SavedBytes = completedInput - output
	if completedInput > 0 {
		job.SavedPercent = float64(job.SavedBytes) / float64(completedInput) * 100
	}
}

func (m *jobManager) get(id string) (Job, bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	job, ok := m.jobs[id]
	if !ok {
		return Job{}, false
	}
	return cloneJob(job), true
}

func (m *jobManager) list() []Job {
	m.mu.RLock()
	defer m.mu.RUnlock()
	jobs := make([]Job, 0, len(m.jobs))
	for _, job := range m.jobs {
		jobs = append(jobs, cloneJob(job))
	}
	for i := 0; i < len(jobs); i++ {
		for j := i + 1; j < len(jobs); j++ {
			if jobs[j].CreatedAt.After(jobs[i].CreatedAt) {
				jobs[i], jobs[j] = jobs[j], jobs[i]
			}
		}
	}
	return jobs
}

func (m *jobManager) persist(job Job) error {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return m.store.saveJob(ctx, m.root, job)
}

// persistTracked skips jobs that were cleared after the snapshot was taken so a
// finishing encode cannot resurrect a deleted row. It holds m.mu for the whole
// save so a concurrent clear() cannot delete the job while the save is in
// flight. It must be called without holding m.mu.
func (m *jobManager) persistTracked(job Job) error {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if _, tracked := m.jobs[job.ID]; !tracked {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return m.store.saveJob(ctx, m.root, job)
}

func (m *jobManager) shutdown() error {
	m.mu.Lock()
	if m.closing {
		m.mu.Unlock()
		m.wg.Wait()
		return nil
	}
	m.closing = true
	for _, cancel := range m.cancels {
		cancel()
	}
	m.cond.Broadcast()
	m.mu.Unlock()
	m.wg.Wait()

	m.mu.Lock()
	snapshots := make([]Job, 0)
	for _, job := range m.jobs {
		if job.Status != "queued" && job.Status != "running" && job.Status != "paused" {
			continue
		}
		job.Status = "interrupted"
		job.Paused = true
		job.StopAfterCurrent = false
		job.FinishedAt = nil
		for index := range job.Tasks {
			task := &job.Tasks[index]
			if task.State == "running" {
				now := time.Now()
				task.State = "interrupted"
				task.Error = "Squeeze stopped before this encode completed"
				task.FinishedAt = &now
			}
		}
		snapshots = append(snapshots, cloneJob(job))
	}
	m.mu.Unlock()
	var joined error
	for _, snapshot := range snapshots {
		joined = errors.Join(joined, m.persist(snapshot))
	}
	return joined
}

func (m *jobManager) hasActive() bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	for _, job := range m.jobs {
		if job.Status == "queued" || job.Status == "running" || job.Status == "paused" {
			return true
		}
	}
	return false
}

func (m *jobManager) pause(jobID string, stopAfterCurrent bool) (Job, error) {
	m.mu.Lock()
	job, ok := m.jobs[jobID]
	if !ok {
		m.mu.Unlock()
		return Job{}, errors.New("job not found")
	}
	if job.Status != "queued" && job.Status != "running" && job.Status != "paused" {
		m.mu.Unlock()
		return Job{}, errors.New("only an active job can be paused")
	}
	if stopAfterCurrent {
		job.StopAfterCurrent = true
	} else {
		job.Paused = true
		job.Status = "paused"
	}
	snapshot := cloneJob(job)
	m.cond.Broadcast()
	m.mu.Unlock()
	if err := m.persist(snapshot); err != nil {
		return Job{}, err
	}
	return snapshot, nil
}

func (m *jobManager) resume(jobID string) (Job, error) {
	m.mu.Lock()
	job, ok := m.jobs[jobID]
	if !ok {
		m.mu.Unlock()
		return Job{}, errors.New("job not found")
	}
	if job.Status != "paused" && job.Status != "interrupted" {
		m.mu.Unlock()
		return Job{}, errors.New("only a paused or interrupted job can be resumed")
	}
	hasQueued := false
	for _, task := range job.Tasks {
		hasQueued = hasQueued || task.State == "queued"
	}
	if !hasQueued {
		m.mu.Unlock()
		return Job{}, errors.New("retry interrupted or failed tasks before resuming")
	}
	job.Paused = false
	job.StopAfterCurrent = false
	job.Status = "queued"
	job.FinishedAt = nil
	snapshot := cloneJob(job)
	m.cond.Broadcast()
	needsRunner := !m.runners[jobID]
	m.mu.Unlock()
	if err := m.persist(snapshot); err != nil {
		return Job{}, err
	}
	if needsRunner {
		m.startRunner(jobID)
	}
	return snapshot, nil
}

func (m *jobManager) cancel(jobID, taskID string) (Job, error) {
	m.mu.Lock()
	job, ok := m.jobs[jobID]
	if !ok {
		m.mu.Unlock()
		return Job{}, errors.New("job not found")
	}
	found := taskID == ""
	if taskID == "" {
		job.Status = "cancelled"
		job.Paused = false
		job.StopAfterCurrent = false
		for index := range job.Tasks {
			task := &job.Tasks[index]
			if task.State == "queued" || task.State == "interrupted" {
				now := time.Now()
				task.State = "cancelled"
				task.FinishedAt = &now
			}
			if cancel := m.cancels[task.ID]; cancel != nil {
				m.cancelRequested[task.ID] = true
				cancel()
			}
		}
	} else {
		for index := range job.Tasks {
			task := &job.Tasks[index]
			if task.ID != taskID {
				continue
			}
			found = true
			switch task.State {
			case "queued", "interrupted":
				now := time.Now()
				task.State = "cancelled"
				task.FinishedAt = &now
			case "running":
				if cancel := m.cancels[task.ID]; cancel != nil {
					m.cancelRequested[task.ID] = true
					cancel()
				}
			default:
				m.mu.Unlock()
				return Job{}, errors.New("only a queued, running, or interrupted task can be cancelled")
			}
			break
		}
	}
	if !found {
		m.mu.Unlock()
		return Job{}, errors.New("task not found")
	}
	snapshot := cloneJob(job)
	m.cond.Broadcast()
	m.mu.Unlock()
	if err := m.persist(snapshot); err != nil {
		return Job{}, err
	}
	return snapshot, nil
}

type retryInspection struct {
	taskID      string
	outputBytes int64
	duration    float64
	completed   bool
}

func (m *jobManager) retry(jobID, taskID string) (Job, error) {
	m.mu.RLock()
	job, ok := m.jobs[jobID]
	if !ok {
		m.mu.RUnlock()
		return Job{}, errors.New("job not found")
	}
	candidates := make([]Task, 0)
	for _, task := range job.Tasks {
		if taskID != "" && task.ID != taskID {
			continue
		}
		if task.State == "failed" || task.State == "interrupted" || task.State == "cancelled" {
			candidates = append(candidates, task)
		}
	}
	m.mu.RUnlock()
	if len(candidates) == 0 {
		return Job{}, errors.New("no failed, interrupted, or cancelled tasks were found")
	}
	inspections := make([]retryInspection, 0, len(candidates))
	for _, task := range candidates {
		inspection := retryInspection{taskID: task.ID}
		outputAbs, _, err := m.fs.outputPath(task.OutputPath)
		if err != nil {
			return Job{}, err
		}
		info, err := os.Stat(outputAbs)
		if err == nil {
			if info.Size() == 0 {
				return Job{}, fmt.Errorf("existing output is empty; move or remove it before retrying: %s", task.OutputPath)
			}
			probeCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			video, probeErr := probeVideo(probeCtx, outputAbs, task.OutputPath, info)
			cancel()
			if probeErr != nil {
				return Job{}, fmt.Errorf("existing output is incomplete; move or remove it before retrying: %s", task.OutputPath)
			}
			inspection.completed = true
			inspection.outputBytes = info.Size()
			inspection.duration = video.Duration
		} else if !errors.Is(err, os.ErrNotExist) {
			return Job{}, err
		}
		inspections = append(inspections, inspection)
	}

	m.mu.Lock()
	job = m.jobs[jobID]
	if job == nil {
		m.mu.Unlock()
		return Job{}, errors.New("job not found")
	}
	for _, inspection := range inspections {
		for index := range job.Tasks {
			task := &job.Tasks[index]
			if task.ID != inspection.taskID {
				continue
			}
			task.Error = ""
			task.OutputGrew = false
			task.Progress = 0
			task.Speed = ""
			task.StartedAt = nil
			task.FinishedAt = nil
			if inspection.completed {
				now := time.Now()
				task.State = "completed"
				task.Progress = 1
				task.OutputBytes = inspection.outputBytes
				task.Duration = inspection.duration
				task.SavedBytes = task.InputBytes - task.OutputBytes
				if task.InputBytes > 0 {
					task.SavedPercent = float64(task.SavedBytes) / float64(task.InputBytes) * 100
				}
				task.FinishedAt = &now
			} else {
				task.State = "queued"
				task.OutputBytes = 0
				task.SavedBytes = 0
				task.SavedPercent = 0
			}
		}
	}
	job.Paused = false
	job.StopAfterCurrent = false
	job.Status = "queued"
	job.FinishedAt = nil
	m.recalculate(job)
	snapshot := cloneJob(job)
	needsRunner := !m.runners[jobID]
	m.cond.Broadcast()
	m.mu.Unlock()
	if err := m.persist(snapshot); err != nil {
		return Job{}, err
	}
	if needsRunner {
		m.startRunner(jobID)
	}
	return snapshot, nil
}

func (m *jobManager) reorder(jobID, taskID, direction string) (Job, error) {
	m.mu.Lock()
	job, ok := m.jobs[jobID]
	if !ok {
		m.mu.Unlock()
		return Job{}, errors.New("job not found")
	}
	index := -1
	for i := range job.Tasks {
		if job.Tasks[i].ID == taskID {
			index = i
			break
		}
	}
	if index == -1 || job.Tasks[index].State != "queued" {
		m.mu.Unlock()
		return Job{}, errors.New("only queued tasks can be reordered")
	}
	target := index - 1
	if direction == "down" {
		target = index + 1
	} else if direction != "up" {
		m.mu.Unlock()
		return Job{}, errors.New("direction must be up or down")
	}
	for target >= 0 && target < len(job.Tasks) && job.Tasks[target].State != "queued" {
		if direction == "up" {
			target--
		} else {
			target++
		}
	}
	if target < 0 || target >= len(job.Tasks) {
		m.mu.Unlock()
		return cloneJob(job), nil
	}
	job.Tasks[index], job.Tasks[target] = job.Tasks[target], job.Tasks[index]
	snapshot := cloneJob(job)
	m.cond.Broadcast()
	m.mu.Unlock()
	if err := m.persist(snapshot); err != nil {
		return Job{}, err
	}
	return snapshot, nil
}

func (m *jobManager) setParallelism(jobID string, parallelism int) (Job, error) {
	if parallelism < 1 || parallelism > 8 {
		return Job{}, errors.New("parallelism must be between 1 and 8")
	}
	m.mu.Lock()
	job, ok := m.jobs[jobID]
	if !ok {
		m.mu.Unlock()
		return Job{}, errors.New("job not found")
	}
	if job.Status != "queued" && job.Status != "running" && job.Status != "paused" {
		m.mu.Unlock()
		return Job{}, errors.New("concurrency can only change for an active job")
	}
	job.Settings.Parallelism = parallelism
	if parallelism == 1 {
		job.Settings.Mode = "sequential"
	} else {
		job.Settings.Mode = "parallel"
	}
	snapshot := cloneJob(job)
	m.cond.Broadcast()
	m.mu.Unlock()
	if err := m.persist(snapshot); err != nil {
		return Job{}, err
	}
	return snapshot, nil
}

func (m *jobManager) clear(jobID string) error {
	m.mu.Lock()
	job, ok := m.jobs[jobID]
	if !ok {
		m.mu.Unlock()
		return errors.New("job not found")
	}
	if job.Status == "queued" || job.Status == "running" || job.Status == "paused" {
		m.mu.Unlock()
		return errors.New("cancel or finish the job before clearing it")
	}
	// A cancelled job keeps a live FFmpeg process and its runner goroutine
	// until the encode actually stops. Removing the job before then would
	// leave those goroutines writing to a deleted entry.
	if m.runners[jobID] {
		m.mu.Unlock()
		return errors.New("this job is still stopping; try again in a moment")
	}
	for _, task := range job.Tasks {
		if task.State == "running" {
			m.mu.Unlock()
			return errors.New("this job is still stopping; try again in a moment")
		}
		if task.UndoAvailable {
			m.mu.Unlock()
			return errors.New("undo or finalize recoverable review actions before clearing this job")
		}
	}
	delete(m.jobs, jobID)
	m.cond.Broadcast()
	// Keep the lock until the row is gone so a finishing encode goroutine
	// (holding RLock in persistTracked) cannot race us and re-insert it.
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	err := m.store.deleteJob(ctx, jobID)
	m.mu.Unlock()
	return err
}

func (m *jobManager) deleteOriginal(jobID, taskID, expectedCleanupMode string) (Task, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	job, ok := m.jobs[jobID]
	if !ok {
		return Task{}, errors.New("job not found")
	}
	for index := range job.Tasks {
		task := &job.Tasks[index]
		if task.ID != taskID {
			continue
		}
		if task.State != "completed" {
			return Task{}, errors.New("only successfully compressed videos can have their original removed")
		}
		if task.ReviewDecision != "" {
			return Task{}, errors.New("this video was already reviewed")
		}
		if task.OriginalDeleted {
			return Task{}, errors.New("the original was already removed")
		}
		if task.Rejected {
			return Task{}, errors.New("the compressed output was rejected")
		}
		outputAbs, _, err := m.fs.resolve(task.OutputPath)
		if err != nil {
			return Task{}, fmt.Errorf("verify compressed output: %w", err)
		}
		outputInfo, err := os.Stat(outputAbs)
		if err != nil || outputInfo.Size() == 0 {
			return Task{}, errors.New("compressed output is missing or empty")
		}
		if outputInfo.Size() != task.OutputBytes {
			return Task{}, errors.New("the compressed output changed after it was encoded; keep both or reject it")
		}
		inputAbs, _, err := m.fs.resolve(task.InputPath)
		if err != nil {
			return Task{}, fmt.Errorf("resolve original: %w", err)
		}
		if inputAbs == outputAbs {
			return Task{}, errors.New("input and output paths unexpectedly match")
		}
		cleanup, err := m.currentCleanupSettings()
		if err != nil {
			return Task{}, err
		}
		if expectedCleanupMode != "" && cleanup.Mode != expectedCleanupMode {
			return Task{}, errors.New("cleanup mode changed; review the confirmation and try again")
		}
		var record TrashRecord
		if cleanup.Mode == cleanupModePermanent {
			if err := os.Remove(inputAbs); err != nil {
				return Task{}, fmt.Errorf("permanently delete original: %w", err)
			}
		} else {
			record, err = m.moveToTrash(jobID, taskID, "approved", task.InputPath)
			if err != nil {
				return Task{}, err
			}
		}
		now := time.Now()
		task.OriginalDeleted = true
		task.ReviewDecision = "approved"
		task.ReviewedAt = &now
		task.CleanupMode = cleanup.Mode
		task.TrashRecordID = record.ID
		task.RecycledPath = record.TrashedPath
		task.UndoAvailable = cleanup.Mode == cleanupModeRecovery
		if err := m.persist(cloneJob(job)); err != nil {
			return Task{}, err
		}
		return *task, nil
	}
	return Task{}, errors.New("task not found")
}

func (m *jobManager) rejectCompressed(jobID, taskID, expectedCleanupMode string) (Task, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	job, ok := m.jobs[jobID]
	if !ok {
		return Task{}, errors.New("job not found")
	}
	for index := range job.Tasks {
		task := &job.Tasks[index]
		if task.ID != taskID {
			continue
		}
		if task.State != "completed" {
			return Task{}, errors.New("only successfully compressed videos can be rejected")
		}
		if task.ReviewDecision != "" {
			return Task{}, errors.New("this video was already reviewed")
		}
		if task.Rejected {
			return Task{}, errors.New("the compressed output was already rejected")
		}
		if task.OriginalDeleted {
			return Task{}, errors.New("the compressed output cannot be rejected after its original was removed")
		}
		inputAbs, _, err := m.fs.resolve(task.InputPath)
		if err != nil {
			return Task{}, fmt.Errorf("verify original: %w", err)
		}
		inputInfo, err := os.Stat(inputAbs)
		if err != nil || inputInfo.Size() == 0 {
			return Task{}, errors.New("the original is missing or empty; refusing to remove the compressed copy")
		}
		outputAbs, _, err := m.fs.resolve(task.OutputPath)
		if err != nil {
			return Task{}, fmt.Errorf("resolve compressed output: %w", err)
		}
		if inputAbs == outputAbs {
			return Task{}, errors.New("input and output paths unexpectedly match")
		}
		cleanup, err := m.currentCleanupSettings()
		if err != nil {
			return Task{}, err
		}
		if expectedCleanupMode != "" && cleanup.Mode != expectedCleanupMode {
			return Task{}, errors.New("cleanup mode changed; review the confirmation and try again")
		}
		var record TrashRecord
		if cleanup.Mode == cleanupModePermanent {
			if err := os.Remove(outputAbs); err != nil {
				return Task{}, fmt.Errorf("permanently delete compressed output: %w", err)
			}
		} else {
			record, err = m.moveToTrash(jobID, taskID, "rejected", task.OutputPath)
			if err != nil {
				return Task{}, err
			}
		}
		now := time.Now()
		task.Rejected = true
		task.ReviewDecision = "rejected"
		task.ReviewedAt = &now
		task.CleanupMode = cleanup.Mode
		task.TrashRecordID = record.ID
		task.RecycledPath = record.TrashedPath
		task.UndoAvailable = cleanup.Mode == cleanupModeRecovery
		m.recalculate(job)
		if err := m.persist(cloneJob(job)); err != nil {
			return Task{}, err
		}
		return *task, nil
	}
	return Task{}, errors.New("task not found")
}

func (m *jobManager) keepBoth(jobID, taskID string) (Task, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	job, ok := m.jobs[jobID]
	if !ok {
		return Task{}, errors.New("job not found")
	}
	for index := range job.Tasks {
		task := &job.Tasks[index]
		if task.ID != taskID {
			continue
		}
		if task.State != "completed" {
			return Task{}, errors.New("only successfully compressed videos can be reviewed")
		}
		if task.ReviewDecision != "" {
			return Task{}, errors.New("this video was already reviewed")
		}
		inputAbs, _, err := m.fs.resolve(task.InputPath)
		if err != nil {
			return Task{}, fmt.Errorf("verify original: %w", err)
		}
		inputInfo, err := os.Stat(inputAbs)
		if err != nil || inputInfo.Size() == 0 {
			return Task{}, errors.New("the original is missing or empty")
		}
		outputAbs, _, err := m.fs.resolve(task.OutputPath)
		if err != nil {
			return Task{}, fmt.Errorf("verify compressed output: %w", err)
		}
		outputInfo, err := os.Stat(outputAbs)
		if err != nil || outputInfo.Size() == 0 {
			return Task{}, errors.New("the compressed output is missing or empty")
		}
		now := time.Now()
		task.ReviewDecision = "kept_both"
		task.ReviewedAt = &now
		task.CleanupMode = ""
		if err := m.persist(cloneJob(job)); err != nil {
			return Task{}, err
		}
		return *task, nil
	}
	return Task{}, errors.New("task not found")
}

func (m *jobManager) undoReview(jobID, taskID string) (Task, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	job, ok := m.jobs[jobID]
	if !ok {
		return Task{}, errors.New("job not found")
	}
	for index := range job.Tasks {
		task := &job.Tasks[index]
		if task.ID != taskID {
			continue
		}
		if !task.UndoAvailable || task.TrashRecordID == 0 {
			return Task{}, errors.New("this review action cannot be undone")
		}
		record, err := m.restoreFromTrash(task.TrashRecordID)
		if err != nil {
			return Task{}, err
		}
		switch record.Decision {
		case "approved":
			task.OriginalDeleted = false
		case "rejected":
			task.Rejected = false
			m.recalculate(job)
		default:
			return Task{}, errors.New("unknown recovery-folder review action")
		}
		task.ReviewDecision = ""
		task.ReviewedAt = nil
		task.TrashRecordID = 0
		task.RecycledPath = ""
		task.UndoAvailable = false
		task.CleanupMode = ""
		if err := m.persist(cloneJob(job)); err != nil {
			return Task{}, err
		}
		return *task, nil
	}
	return Task{}, errors.New("task not found")
}

func cloneJob(job *Job) Job {
	copy := *job
	copy.Tasks = append([]Task(nil), job.Tasks...)
	return copy
}

func randomID() string {
	var raw [8]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return strconv.FormatInt(time.Now().UnixNano(), 36)
	}
	return hex.EncodeToString(raw[:])
}
