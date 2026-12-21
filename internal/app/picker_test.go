package app

import (
	"encoding/base64"
	"testing"
	"unicode/utf16"
)

func TestEncodePowerShellIsBase64UTF16LE(t *testing.T) {
	script := "Write-Host 'Vidéos 視頻 🎬'"
	raw, err := base64.StdEncoding.DecodeString(encodePowerShell(script))
	if err != nil {
		t.Fatal(err)
	}
	if len(raw)%2 != 0 {
		t.Fatalf("odd byte count %d", len(raw))
	}
	units := make([]uint16, len(raw)/2)
	for i := range units {
		units[i] = uint16(raw[2*i]) | uint16(raw[2*i+1])<<8
	}
	if got := string(utf16.Decode(units)); got != script {
		t.Fatalf("decoded %q, want %q", got, script)
	}
}
