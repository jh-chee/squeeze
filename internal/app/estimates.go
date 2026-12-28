package app

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

type EstimateRequest struct {
	Path     string              `json:"path"`
	Settings CompressionSettings `json:"settings"`
}

type CompressionEstimate struct {
	Path               string    `json:"path"`
	Cached             bool      `json:"cached"`
	ProjectedBytes     int64     `json:"projectedBytes"`
	LowerBytes         int64     `json:"lowerBytes"`
	UpperBytes         int64     `json:"upperBytes"`
	SavedBytes         int64     `json:"savedBytes"`
	SavedPercent       float64   `json:"savedPercent"`
	EstimatedSeconds   float64   `json:"estimatedSeconds"`
	EncodingSpeed      float64   `json:"encodingSpeed"`
	SamplePositions    []float64 `json:"samplePositions"`
	TotalSampleSeconds float64   `json:"totalSampleSeconds"`
	SampleCount        int       `json:"sampleCount"`
	CreatedAt          time.Time `json:"createdAt"`
}

func (s *Server) estimateCompression(ctx context.Context, request EstimateRequest) (CompressionEstimate, error) {
	s.mu.RLock()
	if s.fs == nil || s.jobs == nil {
		s.mu.RUnlock()
		return CompressionEstimate{}, errors.New("choose a media folder first")
	}
	fs := s.fs
	manager := s.jobs
	root := fs.root
	capabilities := s.encoderByID
	s.mu.RUnlock()

	if err := manager.validateSettings(&request.Settings); err != nil {
		return CompressionEstimate{}, err
	}
	inputAbs, clean, err := fs.resolve(request.Path)
	if err != nil {
		return CompressionEstimate{}, err
	}
	info, err := os.Stat(inputAbs)
	if err != nil {
		return CompressionEstimate{}, err
	}
	if !info.Mode().IsRegular() {
		return CompressionEstimate{}, errors.New("the estimate source is not a regular file")
	}
	probeCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	video, err := probeVideo(probeCtx, inputAbs, clean, info)
	media, _ := probeMediaInfo(probeCtx, inputAbs)
	cancel()
	if err != nil {
		return CompressionEstimate{}, err
	}
	if video.Duration <= 0 {
		return CompressionEstimate{}, errors.New("the video duration is unavailable")
	}

	settingsJSON, err := json.Marshal(request.Settings)
	if err != nil {
		return CompressionEstimate{}, fmt.Errorf("encode estimate settings: %w", err)
	}
	fingerprint := sha256.Sum256([]byte(strings.Join([]string{
		root,
		clean,
		strconv.FormatInt(info.Size(), 10),
		strconv.FormatInt(info.ModTime().UnixNano(), 10),
		string(settingsJSON),
	}, "\x00")))
	cacheKey := hex.EncodeToString(fingerprint[:])
	cachedJSON, ok, err := s.store.cachedEstimate(ctx, cacheKey)
	if err != nil {
		return CompressionEstimate{}, err
	}
	if ok {
		var cached CompressionEstimate
		if err := json.Unmarshal(cachedJSON, &cached); err != nil {
			return CompressionEstimate{}, fmt.Errorf("decode cached estimate: %w", err)
		}
		cached.Cached = true
		return cached, nil
	}

	copyAudio := keepSourceAudio(media, request.Settings)
	starts, sampleSeconds := estimateSamplePlan(video.Duration)
	tempDir, err := os.MkdirTemp("", "squeeze-estimate-*")
	if err != nil {
		return CompressionEstimate{}, fmt.Errorf("create estimate workspace: %w", err)
	}
	defer os.RemoveAll(tempDir)

	rates := make([]float64, 0, len(starts))
	totalBytes := int64(0)
	totalSampleSeconds := float64(0)
	started := time.Now()
	for index, start := range starts {
		duration := math.Min(sampleSeconds, video.Duration-start)
		if duration <= 0 {
			continue
		}
		output := filepath.Join(tempDir, fmt.Sprintf("sample-%d.%s", index, request.Settings.Container))
		args := []string{
			"-hide_banner", "-loglevel", "error", "-nostdin", "-n",
			"-ss", strconv.FormatFloat(start, 'f', 3, 64),
			"-t", strconv.FormatFloat(duration, 'f', 3, 64),
			"-i", inputAbs,
			"-map", "0:v:0", "-map", "0:a?",
		}
		args = appendTranscodeSettings(
			args,
			request.Settings,
			capabilities[request.Settings.VideoEncoder],
			video.Height,
			fpsModeFlag(),
			copyAudio,
		)
		args = append(args, "-avoid_negative_ts", "make_zero", output)
		command := exec.CommandContext(ctx, "ffmpeg", args...)
		outputText, runErr := command.CombinedOutput()
		if runErr != nil {
			return CompressionEstimate{}, fmt.Errorf(
				"encode sample at %s: %s",
				formatEstimateTimestamp(start),
				truncatedCommandError(runErr, outputText),
			)
		}
		outputInfo, err := os.Stat(output)
		if err != nil || outputInfo.Size() == 0 {
			return CompressionEstimate{}, errors.New("FFmpeg did not produce a valid estimate sample")
		}
		totalBytes += outputInfo.Size()
		totalSampleSeconds += duration
		rates = append(rates, float64(outputInfo.Size())/duration)
	}
	elapsed := time.Since(started).Seconds()
	if totalSampleSeconds <= 0 || len(rates) == 0 {
		return CompressionEstimate{}, errors.New("no estimate samples could be encoded")
	}

	meanRate := float64(totalBytes) / totalSampleSeconds
	minRate, maxRate := rates[0], rates[0]
	for _, rate := range rates[1:] {
		minRate = math.Min(minRate, rate)
		maxRate = math.Max(maxRate, rate)
	}
	if len(rates) == 1 {
		minRate = meanRate * 0.85
		maxRate = meanRate * 1.15
	} else {
		minRate = math.Min(minRate*0.9, meanRate*0.9)
		maxRate = math.Max(maxRate*1.1, meanRate*1.1)
	}
	projectedBytes := int64(math.Round(meanRate * video.Duration))
	speed := totalSampleSeconds / math.Max(elapsed, 0.001)
	estimate := CompressionEstimate{
		Path:               clean,
		ProjectedBytes:     projectedBytes,
		LowerBytes:         int64(math.Round(minRate * video.Duration)),
		UpperBytes:         int64(math.Round(maxRate * video.Duration)),
		SavedBytes:         info.Size() - projectedBytes,
		EstimatedSeconds:   video.Duration / speed,
		EncodingSpeed:      speed,
		SamplePositions:    starts,
		TotalSampleSeconds: totalSampleSeconds,
		SampleCount:        len(rates),
		CreatedAt:          time.Now(),
	}
	if info.Size() > 0 {
		estimate.SavedPercent = float64(estimate.SavedBytes) / float64(info.Size()) * 100
	}
	resultJSON, err := json.Marshal(estimate)
	if err != nil {
		return CompressionEstimate{}, fmt.Errorf("encode estimate result: %w", err)
	}
	if err := s.store.saveEstimate(
		ctx,
		cacheKey,
		root,
		clean,
		info.Size(),
		info.ModTime(),
		settingsJSON,
		resultJSON,
	); err != nil {
		return CompressionEstimate{}, err
	}
	return estimate, nil
}

func estimateSamplePlan(duration float64) ([]float64, float64) {
	if duration <= 3 {
		return []float64{0}, duration
	}
	sampleDuration := math.Min(4, math.Max(1, duration*0.05))
	starts := make([]float64, 0, 3)
	for _, ratio := range []float64{0.15, 0.5, 0.85} {
		start := math.Max(0, math.Min(duration-sampleDuration, duration*ratio-sampleDuration/2))
		if len(starts) == 0 || math.Abs(start-starts[len(starts)-1]) >= sampleDuration*0.8 {
			starts = append(starts, start)
		}
	}
	return starts, sampleDuration
}

func formatEstimateTimestamp(seconds float64) string {
	return (time.Duration(seconds * float64(time.Second))).Round(time.Second).String()
}

func truncatedCommandError(runErr error, output []byte) string {
	message := strings.TrimSpace(string(output))
	if len(message) > 1200 {
		message = message[len(message)-1200:]
	}
	if message == "" {
		return runErr.Error()
	}
	return fmt.Sprintf("%v: %s", runErr, message)
}
