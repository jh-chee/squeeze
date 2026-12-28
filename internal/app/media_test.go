package app

import (
	"errors"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestProbeReason(t *testing.T) {
	abs := "/srv/media/Trips/broken.mp4"
	cases := []struct {
		name string
		err  string
		want string
	}{
		{
			name: "mp4 without moov atom",
			err:  "ffprobe: [mov,mp4,m4a,3gp,3g2,mj2 @ 0x58d2f3e0c340] moov atom not found\n" + abs + ": Invalid data found when processing input",
			want: "moov atom not found; Invalid data found when processing input",
		},
		{
			name: "empty matroska",
			err:  "ffprobe: [matroska,webm @ 0x594d5a1e3340] EBML header parsing failed\n" + abs + ": Invalid data found when processing input",
			want: "EBML header parsing failed; Invalid data found when processing input",
		},
		{
			name: "random bytes",
			err:  "ffprobe: " + abs + ": Invalid data found when processing input\r\n",
			want: "Invalid data found when processing input",
		},
		{
			name: "repeated lines and path inside a message",
			err:  "ffprobe: [h264 @ 0xabc] no frame!\n[h264 @ 0xdef] no frame!\nError reading " + abs + " header\nline four\nline five",
			want: "no frame!; Error reading broken.mp4 header; line four",
		},
		{name: "plain error", err: "no video stream", want: "no video stream"},
		{name: "empty stderr", err: "ffprobe: ", want: "ffprobe could not read the file"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := probeReason(errors.New(tc.err), abs)
			if got != tc.want {
				t.Fatalf("probeReason() = %q, want %q", got, tc.want)
			}
			if strings.Contains(got, "/srv/media") {
				t.Fatalf("reason leaks the absolute path: %q", got)
			}
		})
	}
}

func TestPixelFormatBitDepth(t *testing.T) {
	for format, want := range map[string]int{
		"yuv420p": 8, "yuvj420p": 8, "nv12": 8, "yuv444p": 8, "gbrp": 8,
		"yuv420p10le": 10, "yuv422p10be": 10, "p010le": 10, "gray10le": 10, "yuva444p10le": 10,
		"yuv420p12le": 12, "gbrp12le": 12, "p016le": 16,
		"": 0, "pal8": 0, "rgb48le": 0, "unknown": 0,
	} {
		if got := pixelFormatBitDepth(format); got != want {
			t.Errorf("pixelFormatBitDepth(%q) = %d, want %d", format, got, want)
		}
	}
}

func TestScanReportsUnreadableFiles(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not installed")
	}
	if _, err := exec.LookPath("ffprobe"); err != nil {
		t.Skip("ffprobe not installed")
	}
	root := t.TempDir()
	good := filepath.Join(root, "good.mkv")
	generate := exec.Command(
		"ffmpeg", "-hide_banner", "-loglevel", "error",
		"-f", "lavfi", "-i", "testsrc2=size=320x180:rate=24",
		"-f", "lavfi", "-i", "sine=frequency=800:sample_rate=44100",
		"-t", "1", "-c:v", "libx265", "-preset", "ultrafast", "-c:a", "aac", "-y", good,
	)
	if output, err := generate.CombinedOutput(); err != nil {
		t.Fatalf("generate fixture: %v\n%s", err, output)
	}
	if err := os.WriteFile(filepath.Join(root, "broken.mp4"), []byte("not a video"), 0o644); err != nil {
		t.Fatal(err)
	}
	server, err := NewWithOptions("", Options{DataDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()
	handler := server.Routes()
	postJSON(t, handler, "/api/root", map[string]any{"path": root}, http.StatusOK, nil)

	for range 2 {
		var scan ScanResult
		postJSON(t, handler, "/api/scan", map[string]any{"path": ".", "recursive": true}, http.StatusOK, &scan)
		if len(scan.Videos) != 1 || len(scan.Problems) != 1 || len(scan.Warnings) != 1 {
			t.Fatalf("expected one video and one problem, got %#v", scan)
		}
		problem := scan.Problems[0]
		if problem.Path != "broken.mp4" || problem.Reason != "moov atom not found; Invalid data found when processing input" {
			t.Fatalf("unexpected problem: %#v", problem)
		}
		if scan.Warnings[0] != "broken.mp4: "+problem.Reason {
			t.Fatalf("unexpected warning: %q", scan.Warnings[0])
		}
	}

	var info MediaInfo
	getJSON(t, handler, "/api/media-info?path=good.mkv", &info)
	depth := -1
	for _, stream := range info.Streams {
		if stream.Type == "video" {
			depth = stream.BitDepth
		}
	}
	if depth != 8 {
		t.Fatalf("HEVC video bit depth = %d, want 8 from yuv420p", depth)
	}
}
