package processrun

import (
	"context"
	"os"
	"strings"
	"testing"
)

func TestExecutionEvidenceIsObservedAndSafe(t *testing.T) {
	if os.Getenv("GOTOBOT_EVIDENCE_HELPER") == "1" {
		os.Stdout.WriteString("https://demo.invalid/?token=sensitive-stdout")
		os.Stderr.WriteString("HTTP Error 403 Cookie: sensitive-stderr")
		os.Exit(23)
	}
	var evidence Evidence
	ctx := WithObserver(context.Background(), func(step Evidence) { evidence = step })
	_, err := RunWithOptions(ctx, Options{Env: append(os.Environ(), "GOTOBOT_EVIDENCE_HELPER=1")}, os.Args[0], "-test.run=^TestExecutionEvidenceIsObservedAndSafe$", "--", "--cookies", "sensitive-arg")
	if err == nil || evidence.ExitCode != 23 || evidence.Result != "exit" || !evidence.EndedAt.After(evidence.StartedAt) {
		t.Fatalf("missing real process result: %+v, %v", evidence, err)
	}
	if evidence.Stderr != "HTTP 403" || !strings.Contains(evidence.Command, "[hidden]") || evidence.Stdout != "" {
		t.Fatalf("unsafe or missing diagnostic: %+v", evidence)
	}
}

func TestExecutionSummaryShowsOnlyAllowlistedArguments(t *testing.T) {
	got := safeArguments("yt-dlp", []string{"--no-playlist", "--cookies", "private-file", "private-url"})
	if got != " --no-playlist [hidden] (3)" {
		t.Fatalf("unexpected command summary: %q", got)
	}
}

func TestExecutionEvidenceReportsFailedStartWithoutExitStatus(t *testing.T) {
	var evidence Evidence
	ctx := WithObserver(context.Background(), func(step Evidence) { evidence = step })
	_, err := Run(ctx, t.TempDir()+"/missing-tool")
	if err == nil || evidence.Result != "start" || evidence.ExitCode != -1 {
		t.Fatalf("unexpected launch result: %+v, %v", evidence, err)
	}
}
