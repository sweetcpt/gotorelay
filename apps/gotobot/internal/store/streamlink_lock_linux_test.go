package store

import (
	"bufio"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestStreamlinkLegacyFlock(t *testing.T) {
	if _, err := exec.LookPath("flock"); err != nil {
		t.Skip("requires flock")
	}
	dir := t.TempDir()
	cfg := filepath.Join(dir, "sources.prod.json")
	lock := filepath.Join(dir, "sources.prod.lock")
	alias := filepath.Join(dir, "alias.json")
	if err := os.WriteFile(cfg, []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(cfg, alias); err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), "flock", "-n", lock, "sh", "-c", "echo ready; read line")
	input, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	defer input.Close()
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	if !bufio.NewScanner(out).Scan() {
		t.Fatal("external owner did not start")
	}
	if f, err := LockStreamlinkConfig(alias); err == nil {
		f.Close()
		t.Fatal("concurrent owner accepted")
	}
	if _, err := input.Write([]byte("exit\n")); err != nil {
		t.Fatal(err)
	}
	if err := cmd.Wait(); err != nil {
		t.Fatal(err)
	}
	f, err := LockStreamlinkConfig(alias)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := exec.Command("flock", "-n", "-E", "42", lock, "true").Run(); err == nil {
		t.Fatal("external owner bypassed lock")
	} else if e, ok := err.(*exec.ExitError); !ok || e.ExitCode() != 42 {
		t.Fatal(err)
	}
}

func TestLegacyShowroomUploaderLock(t *testing.T) {
	dir := t.TempDir()
	owner, err := LockShowroomUploader(dir)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, ".upload_lock")
	before, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if second, err := LockShowroomUploader(dir); err == nil {
		second.Close()
		t.Fatal("two upload owners")
	}
	if err := owner.Close(); err != nil {
		t.Fatal(err)
	}
	next, err := LockShowroomUploader(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer next.Close()
	after, err := os.Stat(path)
	if err != nil || !os.SameFile(before, after) {
		t.Fatal("owner lock inode replaced")
	}
}
