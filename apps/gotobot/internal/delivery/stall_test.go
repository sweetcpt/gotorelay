package delivery

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestStallWatcherFiresWithoutProgress(t *testing.T) {
	watcher, ctx := NewStallWatcher(context.Background(), 60*time.Millisecond)
	defer watcher.Stop()
	deadline := time.Now().Add(5 * time.Second)
	for ctx.Err() == nil && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if !watcher.Stalled() {
		t.Fatal("watcher must report stalled when no progress was ever marked")
	}
	if ctx.Err() == nil {
		t.Fatal("derived context must be canceled once the stall fires")
	}
}

func TestStallWatcherSurvivesSteadyProgress(t *testing.T) {
	watcher, ctx := NewStallWatcher(context.Background(), 100*time.Millisecond)
	defer watcher.Stop()
	// Keep reporting real progress for longer than the idle window.
	deadline := time.Now().Add(400 * time.Millisecond)
	for time.Now().Before(deadline) {
		watcher.MarkProgress()
		time.Sleep(20 * time.Millisecond)
	}
	if watcher.Stalled() {
		t.Fatal("steady progress must never trip the idle watchdog")
	}
	if ctx.Err() != nil {
		t.Fatalf("derived context must stay alive under steady progress: %v", ctx.Err())
	}
}

func TestStallWatcherDoesNotTouchParentContext(t *testing.T) {
	parent, cancelParent := context.WithCancel(context.Background())
	defer cancelParent()
	watcher, ctx := NewStallWatcher(parent, 40*time.Millisecond)
	defer watcher.Stop()
	deadline := time.Now().Add(5 * time.Second)
	for ctx.Err() == nil && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if parent.Err() != nil {
		t.Fatal("the parent context must never be canceled by the watcher")
	}
}

// TestCLIUploadFailuresAreAlwaysUncertain pins the P0-3 policy matrix: no
// output, 47%, 100%, irrelevant log lines and empty output all lead to the
// same outcome — uncertain. Output content is never consulted, so a
// percentage can never masquerade as proof that the remote publish step was
// not reached.
func TestCLIUploadFailuresAreAlwaysUncertain(t *testing.T) {
	cases := []string{
		"no output at all",
		"video processing 47%",
		"upload 100% complete, submitting",
		"waiting for network connection...",
		"",
	}
	for _, context := range cases {
		err := UncertainCommandOutcome("biliup", context)
		if !IsUncertain(err) {
			t.Fatalf("context %q: CLI failure must be uncertain, got %v", context, err)
		}
		if !strings.Contains(err.Error(), "no automatic retransmission") {
			t.Fatalf("context %q: the error must state the retention/no-retransmit policy: %v", context, err)
		}
	}
}

// TestCLIUploadersRecordUncertainOnCommandFailure drives both CLI uploaders
// end to end with a binary that cannot run, proving the failure surfaces as
// uncertain rather than a retryable failure.
func TestCLIUploadersRecordUncertainOnCommandFailure(t *testing.T) {
	dir := t.TempDir()
	accountDir := filepath.Join(dir, "accounts")
	if err := os.MkdirAll(accountDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(accountDir, "bot.yaml"), []byte("dummy: true\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(accountDir, "bot.json"), []byte(`{"token_info":{"access_token":"test"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	media := filepath.Join(dir, "video.mp4")
	if err := os.WriteFile(media, []byte("video"), 0o600); err != nil {
		t.Fatal(err)
	}

	biliup := NewBiliupUploaderWithTimeout("definitely-missing-binary-12345", accountDir, 0, 5*time.Second)
	_, err := biliup.Upload(context.Background(), Request{
		Platform: "bilibili", AccountID: "bot", Files: []string{media}, Title: "t",
	})
	if err == nil || !IsUncertain(err) {
		t.Fatalf("biliup command failure must be uncertain, got %v", err)
	}

	acfun := NewAcfunUploaderWithTimeout("definitely-missing-python-12345", filepath.Join(dir, "upload.py"), accountDir, 0, 5*time.Second)
	_, err = acfun.Upload(context.Background(), Request{
		Platform: "acfun", AccountID: "bot", Files: []string{media}, Title: "t",
	})
	if err == nil || !IsUncertain(err) {
		t.Fatalf("acfun command failure must be uncertain, got %v", err)
	}
}

func TestUncertainErrorWrapping(t *testing.T) {
	err := NewUncertainError("upload stalled")
	if !IsUncertain(err) {
		t.Fatal("IsUncertain must accept the wrapped error")
	}
	if !errors.Is(err, ErrUncertain) {
		t.Fatal("errors.Is must unwrap to ErrUncertain")
	}
	if IsUncertain(errors.New("ordinary failure")) {
		t.Fatal("ordinary failures must not be classified uncertain")
	}
}
