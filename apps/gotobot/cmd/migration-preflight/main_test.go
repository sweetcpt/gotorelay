package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRunDryRunIsRepeatableAndDoesNotPrintPrivateIdentifiers(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "snapshot.private.json")
	input := `{"format_version":1,"inventory_complete":false,"producers_paused":false,"drain_samples":[],"sources":[{"platform":"x","account_id":"private-account-name","stream":"timeline","legacy_owner_enabled":true,"go_owner_enabled":false,"go_configured":true,"legacy_identity":{"account_id":"private-account-name","person_id":"person-private","binding_id":"binding-private","source_id":"source-private","profile_url":"https://x.com/private-account-name","target_ids":["private-target"]},"go_identity":{"account_id":"private-account-name","person_id":"person-private","binding_id":"binding-private","source_id":"source-private","profile_url":"https://x.com/private-account-name","target_ids":["private-target"]},"legacy_seen":[{"content_id":"private-content-id","status":"accepted"}],"go_archive":[]}],"evidence":[],"rollback_backups":[]}`
	if err := os.WriteFile(path, []byte(input), 0o600); err != nil {
		t.Fatal(err)
	}
	runOnce := func() (int, string, string) {
		t.Helper()
		var stdout, stderr bytes.Buffer
		code := run([]string{"-snapshot", path, "-dry-run"}, &stdout, &stderr)
		return code, stdout.String(), stderr.String()
	}
	code1, output1, error1 := runOnce()
	code2, output2, error2 := runOnce()
	if code1 != 3 || code2 != 3 {
		t.Fatalf("blocked snapshots must return exit 3, got %d and %d", code1, code2)
	}
	if output1 != output2 || error1 != error2 || error1 != "" {
		t.Fatalf("same input was not repeatable: out=%q/%q err=%q/%q", output1, output2, error1, error2)
	}
	for _, private := range []string{"private-account-name", "person-private", "binding-private", "source-private", "private-target", "private-content-id", path} {
		if strings.Contains(output1, private) {
			t.Fatalf("private input %q leaked into report", private)
		}
	}
	if !strings.Contains(output1, `"dry_run": true`) || !strings.Contains(output1, `"ready_for_cutover": false`) {
		t.Fatalf("expected a dry-run readiness report, got %s", output1)
	}
}

func TestRunRequiresExplicitDryRun(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if code := run([]string{"-snapshot", "snapshot.json"}, &stdout, &stderr); code != 2 {
		t.Fatalf("without -dry-run, exit = %d, want 2", code)
	}
}
