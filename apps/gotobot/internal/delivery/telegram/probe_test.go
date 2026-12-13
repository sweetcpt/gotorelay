package telegram

import (
	"strings"
	"testing"
)

func TestParseVideoProbeOutput(t *testing.T) {
	width, height, duration, err := parseVideoProbeOutput([]byte(`{
        "streams":[{"width":1920,"height":1080}],
        "format":{"duration":"123.456"}
    }`))
	if err != nil {
		t.Fatal(err)
	}
	if width != 1920 || height != 1080 || duration != 123.456 {
		t.Fatalf("probe result = %dx%d %.3f", width, height, duration)
	}
}

func TestParseVideoProbeOutputRejectsInvalidJSON(t *testing.T) {
	_, _, _, err := parseVideoProbeOutput([]byte(`not-json`))
	if err == nil || !strings.Contains(err.Error(), "ffprobe parse") {
		t.Fatalf("error = %v", err)
	}
}

func TestSafeProxyLabelRedactsCredentials(t *testing.T) {
	got := safeProxyLabel("socks5://alice:super-secret@proxy.example:1080")
	if got != "socks5://proxy.example:1080" {
		t.Fatalf("safeProxyLabel = %q", got)
	}
	if strings.Contains(got, "alice") || strings.Contains(got, "super-secret") {
		t.Fatalf("safeProxyLabel leaked credentials: %q", got)
	}
}
