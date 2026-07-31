package main

import "testing"

func TestBrowserURL(t *testing.T) {
	tests := map[string]string{
		"127.0.0.1:8787": "http://127.0.0.1:8787",
		":9000":          "http://127.0.0.1:9000",
		"0.0.0.0:8080":   "http://127.0.0.1:8080",
	}
	for input, expected := range tests {
		if got := browserURL(input); got != expected {
			t.Errorf("browserURL(%q) = %q, want %q", input, got, expected)
		}
	}
}
