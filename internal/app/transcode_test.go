package app

import (
	"context"
	"encoding/json"
	"net/http"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestAppendTranscodeSettings(t *testing.T) {
	capability := EncoderCapability{ID: "libx264", QualityMode: "crf"}
	tests := []struct {
		name      string
		settings  CompressionSettings
		copyAudio bool
		want      []string
		notWant   []string
	}{
		{
			name:     "mp4 keeps frame timing and re-encodes audio",
			settings: CompressionSettings{CRF: 24, Preset: "medium", Audio: "aac", AudioBitrate: 128, Container: "mp4"},
			want:     []string{"-fps_mode vfr", "-c:a aac -b:a 128k", "-movflags +faststart"},
			notWant:  []string{"-c:a copy"},
		},
		{
			name:     "mkv keeps frame timing",
			settings: CompressionSettings{CRF: 24, Preset: "medium", Audio: "none", Container: "mkv"},
			want:     []string{"-fps_mode vfr", "-an"},
			notWant:  []string{"-movflags", "-c:a"},
		},
		{
			name:      "small AAC source is copied",
			settings:  CompressionSettings{CRF: 24, Preset: "medium", Audio: "aac", AudioBitrate: 128, Container: "mp4"},
			copyAudio: true,
			want:      []string{"-c:a copy"},
			notWant:   []string{"-b:a"},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			command := strings.Join(appendTranscodeSettings(nil, test.settings, capability, 720, "-fps_mode", test.copyAudio), " ")
			for _, want := range test.want {
				if !strings.Contains(command, want) {
					t.Errorf("args %q do not contain %q", command, want)
				}
			}
			for _, notWant := range test.notWant {
				if strings.Contains(command, notWant) {
					t.Errorf("args %q unexpectedly contain %q", command, notWant)
				}
			}
		})
	}
}

func TestKeepSourceAudio(t *testing.T) {
	aac := CompressionSettings{Audio: "aac", AudioBitrate: 128}
	video := MediaStream{Type: "video", Codec: "h264", Bitrate: 5_000_000}
	audio := func(codec string, bitrate int64) MediaStream {
		return MediaStream{Type: "audio", Codec: codec, Bitrate: bitrate}
	}
	tests := []struct {
		name     string
		settings CompressionSettings
		streams  []MediaStream
		want     bool
	}{
		{"AAC below target", aac, []MediaStream{video, audio("aac", 96_000)}, true},
		{"AAC at target", aac, []MediaStream{video, audio("aac", 128_000)}, true},
		{"AAC above target", aac, []MediaStream{video, audio("aac", 192_000)}, false},
		{"non-AAC source", aac, []MediaStream{video, audio("opus", 64_000)}, false},
		{"unknown bitrate", aac, []MediaStream{video, audio("aac", 0)}, false},
		{"one stream too big", aac, []MediaStream{video, audio("aac", 96_000), audio("aac", 256_000)}, false},
		{"no audio", aac, []MediaStream{video}, false},
		{"copy setting", CompressionSettings{Audio: "copy", AudioBitrate: 128}, []MediaStream{audio("aac", 96_000)}, false},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := keepSourceAudio(MediaInfo{Streams: test.streams}, test.settings); got != test.want {
				t.Fatalf("keepSourceAudio = %v, want %v", got, test.want)
			}
		})
	}
}

// Phone and screen recordings have a variable frame rate whose r_frame_rate is
// far above the average. The MP4 output must keep the source frames instead of
// padding to r_frame_rate, and a small AAC track must not grow.
func TestEncodeKeepsFrameTimingAndSmallAudio(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not installed")
	}
	root := t.TempDir()
	input := filepath.Join(root, "vfr.mp4")
	generate := exec.Command(
		"ffmpeg", "-hide_banner", "-loglevel", "error",
		"-f", "lavfi", "-i", "testsrc2=size=320x180:rate=60",
		"-f", "lavfi", "-i", "anoisesrc=color=pink:sample_rate=48000:amplitude=0.3",
		"-t", "4", "-vf", `select='lt(n\,30)+not(mod(n\,2))'`, "-vsync", "vfr",
		"-c:v", "libx264", "-preset", "ultrafast", "-crf", "18",
		"-c:a", "aac", "-b:a", "96k", "-shortest", "-y", input,
	)
	if output, err := generate.CombinedOutput(); err != nil {
		t.Fatalf("generate fixture: %v\n%s", err, output)
	}
	source := probeStreams(t, input)

	server, err := NewWithOptions("", Options{DataDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()
	handler := server.Routes()
	postJSON(t, handler, "/api/root", map[string]any{"path": root}, http.StatusOK, nil)
	var job Job
	postJSON(t, handler, "/api/jobs", JobRequest{
		Paths: []string{"vfr.mp4"},
		Settings: CompressionSettings{
			CRF: 30, VideoEncoder: "libx264", Preset: "ultrafast",
			Audio: "aac", AudioBitrate: 128, Container: "mp4", Postfix: "_squeezed",
			Mode: "sequential", Parallelism: 1,
		},
	}, http.StatusAccepted, &job)
	deadline := time.Now().Add(60 * time.Second)
	for time.Now().Before(deadline) {
		getJSON(t, handler, "/api/jobs/"+job.ID, &job)
		if state := job.Tasks[0].State; state != "queued" && state != "running" {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if job.Tasks[0].State != "completed" {
		t.Fatalf("encode did not complete: %#v", job.Tasks[0])
	}

	output := probeStreams(t, filepath.Join(root, "vfr_squeezed.mp4"))
	if output.frames != source.frames {
		t.Fatalf("output has %d frames, source has %d", output.frames, source.frames)
	}
	if output.audioBitrate == 0 || output.audioBitrate > 110_000 {
		t.Fatalf("output audio is %d b/s, source is %d b/s", output.audioBitrate, source.audioBitrate)
	}
}

type streamCounts struct {
	frames       int
	audioBitrate int64
}

func probeStreams(t *testing.T, path string) streamCounts {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	output, err := exec.CommandContext(
		ctx, "ffprobe", "-v", "error", "-count_packets",
		"-show_entries", "stream=codec_type,nb_read_packets,bit_rate", "-of", "json", path,
	).Output()
	if err != nil {
		t.Fatalf("ffprobe %s: %v", path, err)
	}
	var data struct {
		Streams []struct {
			CodecType string `json:"codec_type"`
			Packets   string `json:"nb_read_packets"`
			BitRate   string `json:"bit_rate"`
		} `json:"streams"`
	}
	if err := json.Unmarshal(output, &data); err != nil {
		t.Fatal(err)
	}
	var counts streamCounts
	for _, stream := range data.Streams {
		switch stream.CodecType {
		case "video":
			counts.frames, _ = strconv.Atoi(stream.Packets)
		case "audio":
			counts.audioBitrate, _ = strconv.ParseInt(stream.BitRate, 10, 64)
		}
	}
	return counts
}
