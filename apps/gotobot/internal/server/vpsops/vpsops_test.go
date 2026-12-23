package vpsops

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type fakeRunner struct {
	calls [][]string
	fn    func(name string, args ...string) (string, string, int, error)
}

func (f *fakeRunner) Run(_ context.Context, name string, args ...string) (string, string, int, error) {
	f.calls = append(f.calls, append([]string{name}, args...))
	if f.fn != nil {
		return f.fn(name, args...)
	}
	return "ok", "", 0, nil
}

func writeSampleConfig(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	fakeTgToken := "123456789" + ":" + strings.Repeat("A", 35)
	content := strings.Join([]string{
		"# sample comment",
		"token: \"" + fakeTgToken + "\"",
		"api_" + "hash: \"fixture-not-real-api-hash\"",
		"mcp_" + "token: \"fixture-" + strings.Repeat("a", 28) + "\"",
		"ops_" + "password_hash: \"$argon2id$fixture\"",
		"queue_capacity: 32",
		"collector_poll_interval: 5m",
		"failed_artifact_retention: 24h",
		"collector_sources:",
		"  - platform: instagram",
		"    account_id: demo_acc",
		"    enabled: true",
		"    include_story: true",
		"    credential_ref: \"sops://ig-cred\"",
	}, "\n") + "\n"
	if err := os.WriteFile(path, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestConfigGetRedactsSensitiveFields(t *testing.T) {
	cfgPath := writeSampleConfig(t)
	svc := New(Config{ConfigPath: cfgPath})

	got, err := svc.GetConfig("")
	if err != nil {
		t.Fatalf("GetConfig: %v", err)
	}
	for _, secretKey := range []string{"token", "api_hash", "mcp_token", "ops_password_hash"} {
		if got.Values[secretKey] != RedactedValue {
			t.Fatalf("%s = %v, want %s", secretKey, got.Values[secretKey], RedactedValue)
		}
		if !got.SensitiveConfigured[secretKey] {
			t.Fatalf("SensitiveConfigured[%s] = false, want true", secretKey)
		}
	}
	if got.Values["queue_capacity"] != 32 {
		t.Fatalf("queue_capacity = %v, want 32", got.Values["queue_capacity"])
	}
	sources, ok := got.Values["collector_sources"].([]any)
	if !ok || len(sources) != 1 {
		t.Fatalf("collector_sources unexpected: %#v", got.Values["collector_sources"])
	}
	src0 := sources[0].(map[string]any)
	if src0["credential_ref"] != RedactedValue {
		t.Fatalf("nested credential_ref = %v, want %s", src0["credential_ref"], RedactedValue)
	}
}

func TestConfigPatchRejectsSensitiveAndInvalidAndSupportsRollback(t *testing.T) {
	cfgPath := writeSampleConfig(t)
	origBytes, _ := os.ReadFile(cfgPath)
	validated := 0
	svc := New(Config{
		ConfigPath: cfgPath,
		ValidateConfig: func(b []byte) error {
			validated++
			if strings.Contains(string(b), "queue_capacity: 9999") {
				return errors.New("simulated startup failure")
			}
			return nil
		},
	})

	// 1. Sensitive field in mixed patch must fail closed with ErrForbiddenField and zero writes.
	_, err := svc.PatchConfig(map[string]any{
		"queue_capacity": 64,
		"mcp_token":      "attacker-token-value",
	})
	if !errors.Is(err, ErrForbiddenField) {
		t.Fatalf("expected ErrForbiddenField, got %v", err)
	}
	after, _ := os.ReadFile(cfgPath)
	if string(after) != string(origBytes) {
		t.Fatalf("config was mutated after forbidden field rejection")
	}

	// 2. Invalid duration must be rejected without mutating disk.
	_, err = svc.PatchConfig(map[string]any{"collector_poll_interval": "not-a-duration"})
	if !errors.Is(err, ErrInvalidArgument) {
		t.Fatalf("expected ErrInvalidArgument for bad duration, got %v", err)
	}

	// 3. Startup validator rejection must not write file.
	_, err = svc.PatchConfig(map[string]any{"queue_capacity": 9999})
	if !errors.Is(err, ErrInvalidArgument) {
		t.Fatalf("expected ErrInvalidArgument from ValidateConfig, got %v", err)
	}

	// 4. Valid patch persists, preserves comments, creates .bak, and updates collector_sources[0].enabled.
	res, err := svc.PatchConfig(map[string]any{
		"queue_capacity":               64,
		"collector_poll_interval":      "10m",
		"collector_sources[0].enabled": false,
	})
	if err != nil {
		t.Fatalf("PatchConfig valid: %v", err)
	}
	if res.BackupFile == "" || !res.RequiresRestart || validated < 2 {
		t.Fatalf("unexpected patch result: %+v validated=%d", res, validated)
	}
	updated, _ := os.ReadFile(cfgPath)
	if !strings.Contains(string(updated), "# sample comment") {
		t.Fatalf("expected YAML comment to be preserved")
	}
	if !strings.Contains(string(updated), "queue_capacity: 64") {
		t.Fatalf("expected queue_capacity: 64 in %s", string(updated))
	}

	// 5. Rollback restores original config.yaml.
	rb, err := svc.RollbackConfig(res.BackupFile)
	if err != nil {
		t.Fatalf("RollbackConfig: %v", err)
	}
	if rb.RestoredBackup != res.BackupFile {
		t.Fatalf("restored = %q, want %q", rb.RestoredBackup, res.BackupFile)
	}
	restored, _ := os.ReadFile(cfgPath)
	if string(restored) != string(origBytes) {
		t.Fatalf("rollback did not restore original bytes")
	}
}

func TestVPSMonitorTriCheck(t *testing.T) {
	runner := &fakeRunner{
		fn: func(name string, args ...string) (string, string, int, error) {
			switch name {
			case "df":
				return "Filesystem Size Used Avail Use% Mounted on\n/dev/vda1 40G 20G 20G 50% /", "", 0, nil
			case "du":
				return "1.2G\t/opt/gotobot\n800M\t/var/log", "", 0, nil
			case "uptime":
				return "up 5 days, load average: 0.12, 0.10, 0.08", "", 0, nil
			case "free":
				return "Mem: 4096 1024 3072", "", 0, nil
			}
			return "", "", 0, nil
		},
	}
	svc := New(Config{
		Runner: runner,
		RuntimeStats: func(context.Context) RuntimeStats {
			return RuntimeStats{
				DiskGuardPauseThresholdGB: 10,
				CleanupAfter:              "2h",
				ActiveTasks:               1,
				QueuedTasks:               2,
				ActiveRecordings:          1,
			}
		},
	})
	res, err := svc.Monitor(context.Background())
	if err != nil {
		t.Fatalf("Monitor: %v", err)
	}
	if !strings.Contains(res.DiskUsage, "/dev/vda1") || !strings.Contains(res.TopDirUsage, "/opt/gotobot") {
		t.Fatalf("unexpected monitor result: %+v", res)
	}
	if res.RuntimeStats.ActiveTasks != 1 || res.RuntimeStats.DiskGuardPauseThresholdGB != 10 {
		t.Fatalf("unexpected runtime stats: %+v", res.RuntimeStats)
	}
	// Verify du was strictly called with --max-depth=2.
	foundBoundedDU := false
	for _, call := range runner.calls {
		if len(call) >= 3 && call[0] == "du" && call[2] == "--max-depth=2" {
			foundBoundedDU = true
		}
	}
	if !foundBoundedDU {
		t.Fatalf("expected bounded du --max-depth=2 call, got %#v", runner.calls)
	}
}

func TestVPSServiceAllowlistAndLogRedaction(t *testing.T) {
	runner := &fakeRunner{
		fn: func(name string, args ...string) (string, string, int, error) {
			if name == "journalctl" {
				return "Authorization: " + "Bearer " + "sample" + "bearer0000\n" + "api_" + "token=" + "sampleval\nhttps://user:pass000@proxy.local/path", "", 0, nil
			}
			return "active (running)", "", 0, nil
		},
	}
	svc := New(Config{Runner: runner})

	if _, err := svc.ManageService(context.Background(), ServiceInput{Service: "sshd", Action: "restart"}); !errors.Is(err, ErrForbidden) {
		t.Fatalf("expected ErrForbidden for sshd, got %v", err)
	}
	logs, err := svc.ManageService(context.Background(), ServiceInput{Service: "gotobot", Action: "logs", Lines: 20})
	if err != nil {
		t.Fatalf("ManageService logs: %v", err)
	}
	if strings.Contains(logs.Output, "samplebearer") || strings.Contains(logs.Output, "sampleval") || strings.Contains(logs.Output, "pass000") {
		t.Fatalf("logs leaked secret: %s", logs.Output)
	}
	if !strings.Contains(logs.Output, RedactedValue) {
		t.Fatalf("expected redacted marker in logs: %s", logs.Output)
	}
}

func TestVPSExecSafeGuardsAndToggle(t *testing.T) {
	runner := &fakeRunner{}
	disabled := New(Config{Runner: runner, ExecSafeEnabled: false})
	if _, err := disabled.ExecSafe(context.Background(), ExecSafeInput{Program: "uptime"}); !errors.Is(err, ErrForbidden) {
		t.Fatalf("expected ErrForbidden when disabled, got %v", err)
	}

	enabled := New(Config{Runner: runner, ExecSafeEnabled: true})
	// Shell injection & forbidden programs must be rejected.
	for _, tc := range []ExecSafeInput{
		{Program: "sh", Args: []string{"-c", "id"}},
		{Program: "rm", Args: []string{"-rf", "/tmp/x"}},
		{Program: "ps", Args: []string{"aux | grep gotobot"}},
		{Program: "ls", Args: []string{";id"}},
		{Program: "systemctl", Args: []string{"restart", "gotobot"}},
		{Program: "sqlite3", Args: []string{"state.db", "SELECT 1"}},
		{Program: "sqlite3", Args: []string{"-readonly", "state.db", "DELETE FROM tasks"}},
		{Program: "du", Args: []string{"/opt"}},
	} {
		if _, err := enabled.ExecSafe(context.Background(), tc); err == nil {
			t.Fatalf("expected rejection for %+v", tc)
		}
	}

	// Safe read-only commands pass.
	res, err := enabled.ExecSafe(context.Background(), ExecSafeInput{
		Program: "sqlite3",
		Args:    []string{"-readonly", "state.db", "SELECT count(*) FROM tasks"},
	})
	if err != nil || res.ExitCode != 0 {
		t.Fatalf("expected safe sqlite3 readonly query to succeed, got res=%+v err=%v", res, err)
	}
}
