package app

import (
	"errors"
	"os/exec"
	"sort"
	"strconv"
	"strings"
	"sync"
)

type EncoderCapability struct {
	ID          string `json:"id"`
	Label       string `json:"label"`
	Codec       string `json:"codec"`
	Hardware    bool   `json:"hardware"`
	Vendor      string `json:"vendor"`
	Description string `json:"description"`
	QualityMode string `json:"-"`
}

var knownEncoders = []EncoderCapability{
	{
		ID: "libx264", Label: "H.264 · x264", Codec: "H.264", Vendor: "CPU",
		Description: "Best compatibility and a dependable default.", QualityMode: "crf",
	},
	{
		ID: "libx265", Label: "H.265 · x265", Codec: "H.265 / HEVC", Vendor: "CPU",
		Description: "Smaller files at similar quality, but slower to encode.", QualityMode: "crf",
	},
	{
		ID: "h264_nvenc", Label: "H.264 · NVIDIA", Codec: "H.264", Hardware: true, Vendor: "NVIDIA",
		Description: "Fast GPU encoding with broad playback support.", QualityMode: "nvenc",
	},
	{
		ID: "hevc_nvenc", Label: "H.265 · NVIDIA", Codec: "H.265 / HEVC", Hardware: true, Vendor: "NVIDIA",
		Description: "Fast GPU encoding with better compression.", QualityMode: "nvenc",
	},
	{
		ID: "h264_qsv", Label: "H.264 · Intel QSV", Codec: "H.264", Hardware: true, Vendor: "Intel",
		Description: "Fast encoding on supported Intel graphics.", QualityMode: "qsv",
	},
	{
		ID: "hevc_qsv", Label: "H.265 · Intel QSV", Codec: "H.265 / HEVC", Hardware: true, Vendor: "Intel",
		Description: "Efficient HEVC on supported Intel graphics.", QualityMode: "qsv",
	},
	{
		ID: "h264_amf", Label: "H.264 · AMD", Codec: "H.264", Hardware: true, Vendor: "AMD",
		Description: "Fast encoding on supported AMD graphics.", QualityMode: "amf",
	},
	{
		ID: "hevc_amf", Label: "H.265 · AMD", Codec: "H.265 / HEVC", Hardware: true, Vendor: "AMD",
		Description: "Efficient HEVC on supported AMD graphics.", QualityMode: "amf",
	},
}

func discoverEncoders() ([]EncoderCapability, map[string]EncoderCapability, error) {
	output, err := exec.Command("ffmpeg", "-hide_banner", "-encoders").CombinedOutput()
	if err != nil {
		return nil, nil, errors.New("could not inspect FFmpeg video encoders")
	}
	compiled := make(map[string]bool)
	for _, line := range strings.Split(string(output), "\n") {
		fields := strings.Fields(line)
		if len(fields) >= 2 && strings.HasPrefix(fields[0], "V") {
			compiled[fields[1]] = true
		}
	}
	available := make([]EncoderCapability, 0)
	byID := make(map[string]EncoderCapability)
	for _, capability := range knownEncoders {
		if compiled[capability.ID] {
			available = append(available, capability)
			byID[capability.ID] = capability
		}
	}
	if len(available) == 0 {
		return nil, nil, errors.New("FFmpeg has no supported H.264 or H.265 encoder")
	}
	sort.SliceStable(available, func(i, j int) bool {
		if available[i].Hardware != available[j].Hardware {
			return !available[i].Hardware
		}
		return available[i].Label < available[j].Label
	})
	return available, byID, nil
}

// fpsModeFlag picks the option that keeps source frame timing: FFmpeg 9.0
// removed -vsync, and FFmpeg before 5.1 has no -fps_mode.
var fpsModeFlag = sync.OnceValue(func() string {
	output, _ := exec.Command("ffmpeg", "-hide_banner", "-h", "long").CombinedOutput()
	if strings.Contains(string(output), "-fps_mode") {
		return "-fps_mode"
	}
	return "-vsync"
})

func videoEncoderArgs(settings CompressionSettings, capability EncoderCapability) []string {
	quality := strconv.Itoa(settings.CRF)
	switch capability.QualityMode {
	case "nvenc":
		return []string{
			"-c:v", capability.ID,
			"-preset", hardwarePreset(settings.Preset),
			"-rc:v", "vbr",
			"-cq:v", quality,
			"-b:v", "0",
		}
	case "qsv":
		return []string{
			"-c:v", capability.ID,
			"-preset", settings.Preset,
			"-global_quality:v", quality,
		}
	case "amf":
		return []string{
			"-c:v", capability.ID,
			"-quality", amfQuality(settings.Preset),
			"-rc", "cqp",
			"-qp_i", quality,
			"-qp_p", quality,
		}
	default:
		return []string{
			"-c:v", capability.ID,
			"-preset", settings.Preset,
			"-crf", quality,
		}
	}
}

func hardwarePreset(preset string) string {
	switch preset {
	case "ultrafast", "superfast", "veryfast", "faster", "fast":
		return "fast"
	case "slow", "slower", "veryslow":
		return "slow"
	default:
		return "medium"
	}
}

func amfQuality(preset string) string {
	switch hardwarePreset(preset) {
	case "fast":
		return "speed"
	case "slow":
		return "quality"
	default:
		return "balanced"
	}
}
