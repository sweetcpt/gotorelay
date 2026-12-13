package worker

import "testing"

func TestSetFFprobePathTrimsWhitespace(t *testing.T) {
	worker := &Worker{}
	worker.SetFFprobePath("  /opt/ffmpeg/bin/ffprobe  ")
	if worker.ffprobePath != "/opt/ffmpeg/bin/ffprobe" {
		t.Fatalf("ffprobe path = %q", worker.ffprobePath)
	}
}
