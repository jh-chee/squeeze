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
}

type JobRequest struct {
	Paths    []string            `json:"paths"`
	Settings CompressionSettings `json:"settings"`
}

type jobManager struct {
	mu       sync.RWMutex
	fs       *sandbox
	jobs     map[string]*Job
	encoders map[string]EncoderCapability
}

func newJobManager(fs *sandbox, encoders map[string]EncoderCapability) *jobManager {
	return &jobManager{fs: fs, jobs: make(map[string]*Job), encoders: encoders}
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
		if _, statErr := os.Stat(outputAbs); statErr == nil {
			return Job{}, fmt.Errorf("output already exists: %s", outputClean)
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

	m.mu.Lock()
	m.jobs[job.ID] = job
	snapshot := cloneJob(job)
	m.mu.Unlock()
	go m.run(job.ID)
	return snapshot, nil
}

func buildOutputPath(input, postfix, container string) string {
	ext := filepath.Ext(input)
	base := strings.TrimSuffix(input, ext)
	return filepath.ToSlash(base + postfix + "." + container)
}

func (m *jobManager) run(jobID string) {
	m.mu.Lock()
	job := m.jobs[jobID]
	job.Status = "running"
	parallelism := job.Settings.Parallelism
	taskCount := len(job.Tasks)
	m.mu.Unlock()

	work := make(chan int)
	var wg sync.WaitGroup
	for range parallelism {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for index := range work {
				m.runTask(jobID, index)
			}
		}()
	}
	for index := range taskCount {
		work <- index
	}
	close(work)
	wg.Wait()

	now := time.Now()
	m.mu.Lock()
	job = m.jobs[jobID]
	failed := false
	for _, task := range job.Tasks {
		if task.State == "failed" {
			failed = true
		}
	}
	if failed {
		job.Status = "completed_with_errors"
	} else {
		job.Status = "completed"
	}
	job.FinishedAt = &now
	m.recalculate(job)
	m.mu.Unlock()
}

func (m *jobManager) runTask(jobID string, index int) {
	now := time.Now()
	m.mu.Lock()
	job := m.jobs[jobID]
	task := &job.Tasks[index]
	task.State = "running"
	task.StartedAt = &now
	settings := job.Settings
	inputPath := task.InputPath
	outputPath := task.OutputPath
	duration := task.Duration
	m.mu.Unlock()

	inputAbs, _, err := m.fs.resolve(inputPath)
	if err != nil {
		m.failTask(jobID, index, err)
		return
	}
	inputInfo, err := os.Stat(inputAbs)
	if err != nil {
		m.failTask(jobID, index, err)
		return
	}
	probeCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	video, err := probeVideo(probeCtx, inputAbs, inputPath, inputInfo)
	cancel()
	if err != nil {
		m.failTask(jobID, index, err)
		return
	}
	duration = video.Duration
	m.mu.Lock()
	m.jobs[jobID].Tasks[index].Duration = video.Duration
	m.mu.Unlock()

	outputAbs, _, err := m.fs.outputPath(outputPath)
	if err != nil {
		m.failTask(jobID, index, err)
		return
	}
	if _, err := os.Stat(outputAbs); err == nil {
		m.failTask(jobID, index, errors.New("output appeared while job was queued; refusing to overwrite it"))
		return
	} else if !errors.Is(err, os.ErrNotExist) {
		m.failTask(jobID, index, err)
		return
	}

	args := []string{"-hide_banner", "-nostdin", "-n", "-i", inputAbs, "-map", "0:v:0", "-map", "0:a?"}
	args = append(args, videoEncoderArgs(settings, m.encoders[settings.VideoEncoder])...)
	if settings.MaxHeight > 0 && video.Height > settings.MaxHeight {
		args = append(args, "-vf", fmt.Sprintf("scale=-2:%d", settings.MaxHeight))
	}
	switch settings.Audio {
	case "none":
		args = append(args, "-an")
	case "copy":
		args = append(args, "-c:a", "copy")
	default:
		args = append(args, "-c:a", "aac", "-b:a", fmt.Sprintf("%dk", settings.AudioBitrate))
	}
	if settings.Container == "mp4" {
		args = append(args, "-movflags", "+faststart")
	}
	args = append(args, "-progress", "pipe:1", "-nostats", outputAbs)

	cmd := exec.Command("ffmpeg", args...)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		m.failTask(jobID, index, err)
		return
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		m.failTask(jobID, index, err)
		return
	}

	scanner := bufio.NewScanner(stdout)
	for scanner.Scan() {
		key, value, ok := strings.Cut(scanner.Text(), "=")
		if !ok {
			continue
		}
		m.mu.Lock()
		current := &m.jobs[jobID].Tasks[index]
		switch key {
		case "out_time_ms":
			microseconds, _ := strconv.ParseFloat(value, 64)
			if duration > 0 {
				current.Progress = min(0.995, microseconds/(duration*1_000_000))
			}
		case "speed":
			current.Speed = value
		}
		m.mu.Unlock()
	}
	waitErr := cmd.Wait()
	if waitErr != nil {
		_ = os.Remove(outputAbs)
		message := strings.TrimSpace(stderr.String())
		if len(message) > 1200 {
			message = message[len(message)-1200:]
		}
		m.failTask(jobID, index, fmt.Errorf("%v: %s", waitErr, message))
		return
	}
	outputInfo, err := os.Stat(outputAbs)
	if err != nil || outputInfo.Size() == 0 {
		_ = os.Remove(outputAbs)
		m.failTask(jobID, index, errors.New("FFmpeg exited without a valid output"))
		return
	}

	finished := time.Now()
	m.mu.Lock()
	job = m.jobs[jobID]
	task = &job.Tasks[index]
	task.State = "completed"
	task.Progress = 1
	task.OutputBytes = outputInfo.Size()
	task.SavedBytes = task.InputBytes - task.OutputBytes
	if task.InputBytes > 0 {
		task.SavedPercent = (float64(task.SavedBytes) / float64(task.InputBytes)) * 100
	}
	task.FinishedAt = &finished
	m.recalculate(job)
	m.mu.Unlock()
}

func (m *jobManager) failTask(jobID string, index int, err error) {
	now := time.Now()
	m.mu.Lock()
	task := &m.jobs[jobID].Tasks[index]
	task.State = "failed"
	task.Error = err.Error()
	task.FinishedAt = &now
	m.mu.Unlock()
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

func (m *jobManager) deleteOriginal(jobID, taskID string) (Task, error) {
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
		inputAbs, _, err := m.fs.resolve(task.InputPath)
		if err != nil {
			return Task{}, fmt.Errorf("resolve original: %w", err)
		}
		if inputAbs == outputAbs {
			return Task{}, errors.New("input and output paths unexpectedly match")
		}
		if err := os.Remove(inputAbs); err != nil {
			return Task{}, fmt.Errorf("remove original: %w", err)
		}
		now := time.Now()
		task.OriginalDeleted = true
		task.ReviewDecision = "approved"
		task.ReviewedAt = &now
		return *task, nil
	}
	return Task{}, errors.New("task not found")
}

func (m *jobManager) rejectCompressed(jobID, taskID string) (Task, error) {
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
		if err := os.Remove(outputAbs); err != nil {
			return Task{}, fmt.Errorf("remove compressed output: %w", err)
		}
		now := time.Now()
		task.Rejected = true
		task.ReviewDecision = "rejected"
		task.ReviewedAt = &now
		m.recalculate(job)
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
