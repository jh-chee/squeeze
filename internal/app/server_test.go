package app

import "testing"

func TestFFmpegInstallHint(t *testing.T) {
	for goos, want := range map[string]string{
		"windows": "winget install Gyan.FFmpeg",
		"darwin":  "brew install ffmpeg",
		"linux":   "sudo apt install ffmpeg (or your distribution's ffmpeg package)",
	} {
		if got := ffmpegInstallHint(goos); got != want {
			t.Errorf("ffmpegInstallHint(%q) = %q, want %q", goos, got, want)
		}
	}
}
