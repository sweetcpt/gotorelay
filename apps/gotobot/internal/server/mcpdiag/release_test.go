package mcpdiag

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRuntimeReleaseVerifiesFixedManifestAndExecutable(t *testing.T) {
	root := t.TempDir()
	commit := strings.Repeat("a", 40)
	release := "gotorelay-" + commit[:12]
	write := func(path string, data []byte) {
		t.Helper()
		if err := os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	marshal := func(v any) []byte {
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	exe := filepath.Join(root, "gotobot")
	write(exe, []byte("fixture executable bytes"))
	digest, err := executableSHA(exe)
	if err != nil {
		t.Fatal(err)
	}
	modified := false
	check := func(want string) releaseEvidence {
		t.Helper()
		got := verifyRuntimeRelease(exe, exe, commit, &modified, true)
		if got.State != want {
			t.Fatalf("state=%s want=%s evidence=%+v", got.State, want, got)
		}
		return got
	}
	if got := check("unavailable"); got.SHA256 != digest || got.ReleaseID != "unknown" {
		t.Fatal(got)
	}
	manifest := marshal(map[string]any{"schema_version": 1, "release_version": "v0.3.13", "release_id": release, "build_commit": commit, "platform": map[string]any{"os": "linux", "arch": "amd64", "cgo": false}, "binaries": map[string]any{"go/gotobot": map[string]any{"command_path": "gotobot/cmd/gotobot", "vcs_revision": commit, "vcs_modified": false, "sha256": digest, "goos": "linux", "goarch": "amd64"}}})
	manifestSHA := sha256.Sum256(manifest)
	provenance := marshal(map[string]any{"schema_version": 1, "release_version": "v0.3.13", "release_id": release, "build_commit": commit, "manifest_sha256": hex.EncodeToString(manifestSHA[:]), "binary_sha256": map[string]string{"go/gotobot": digest}})
	write(filepath.Join(root, "MANIFEST.json"), manifest)
	write(filepath.Join(root, "PROVENANCE.json"), provenance)
	write(filepath.Join(root, "COMMIT"), []byte(commit+"\n"))
	if got := check("verified"); got.SHA256 != digest || got.ReleaseID != release || got.Version != "v0.3.13" {
		t.Fatal(got)
	}
	write(filepath.Join(root, "MANIFEST.json"), []byte("{"))
	check("invalid") // malformed manifest
	write(filepath.Join(root, "MANIFEST.json"), manifest)
	modified = true
	check("invalid")
	modified = false
	write(filepath.Join(root, "COMMIT"), []byte(strings.Repeat("b", 40)))
	check("invalid")
	write(filepath.Join(root, "COMMIT"), []byte(commit))
	write(filepath.Join(root, "MANIFEST.json"), append(manifest, ' '))
	check("invalid") // exact manifest SHA changed
	write(filepath.Join(root, "MANIFEST.json"), manifest)
	write(exe, []byte("tampered executable"))
	if got := check("invalid"); got.ReleaseID != "unknown" || got.SHA256 == digest {
		t.Fatal(got)
	}
}

func TestRuntimeReleaseRejectsOversizedMetadata(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "MANIFEST.json"), make([]byte, maxReleaseMetadata+1), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := readReleaseMetadata(root, "MANIFEST.json"); err == nil {
		t.Fatal("unbounded metadata accepted")
	}
}

func TestMonitorVersionVerifiesBothInstallLayouts(t *testing.T) {
	for _, layout := range []string{"gotorelay", "tg-bot-go"} {
		t.Run(layout, func(t *testing.T) {
			opt := t.TempDir()
			root := filepath.Join(opt, layout)
			dir := filepath.Join(root, "monitor")
			if layout == "tg-bot-go" {
				dir = filepath.Join(opt, "idol-monitor")
			}
			for _, path := range []string{root, dir} {
				if err := os.MkdirAll(path, 0755); err != nil {
					t.Fatal(err)
				}
			}
			write := func(path string, data []byte) {
				t.Helper()
				if err := os.WriteFile(path, data, 0600); err != nil {
					t.Fatal(err)
				}
			}
			writeJSON := func(name string, value any) string {
				t.Helper()
				raw, err := json.Marshal(value)
				if err != nil {
					t.Fatal(err)
				}
				write(filepath.Join(root, name), raw)
				sum := sha256.Sum256(raw)
				return hex.EncodeToString(sum[:])
			}
			commit := strings.Repeat("a", 40)
			parent := ComponentVersion{State: "verified", Commit: commit, Version: "v0.3.13", ReleaseID: "gotorelay-" + commit[:12]}
			manifest := releaseManifest{SchemaVersion: 1, ReleaseVersion: parent.Version, ReleaseID: parent.ReleaseID, BuildCommit: commit}
			cgo := false
			manifest.Platform.OS, manifest.Platform.Arch, manifest.Platform.CGO = "linux", "amd64", &cgo
			for _, name := range []string{"control.py", "instagram_pool.py", "scoped_media.py", "scoped_media_guest.py", "requirements.txt", "requirements-scoped-media.txt"} {
				data := []byte(name)
				sum := sha256.Sum256(data)
				manifest.RuntimeFiles = append(manifest.RuntimeFiles, releaseRuntimeFile{Path: "monitor/" + name, SHA256: hex.EncodeToString(sum[:])})
				if layout != "tg-bot-go" || strings.HasSuffix(name, ".py") {
					write(filepath.Join(dir, name), data)
				}
			}
			write(filepath.Join(root, "COMMIT"), []byte(commit))
			writeJSON("PROVENANCE.json", releaseProvenance{
				SchemaVersion: 1, ReleaseVersion: parent.Version, ReleaseID: parent.ReleaseID, BuildCommit: commit,
				ManifestSHA256: writeJSON("MANIFEST.json", manifest),
			})
			executable := filepath.Join(root, "gotobot")
			if layout == "tg-bot-go" {
				executable = filepath.Join(root, "tgbot")
			}
			got := monitorVersion(executable, parent)
			if got.State != "verified" || got.Version != parent.Version || got.ReleaseID != parent.ReleaseID || got.Commit != commit || !shaPattern.MatchString(got.ArtifactSHA256) {
				t.Fatalf("installed monitor evidence = %+v", got)
			}
			write(filepath.Join(dir, "control.py"), []byte("different bytes"))
			if got := monitorVersion(executable, parent); got.State != "mismatch" || got.Version != "unknown" {
				t.Fatalf("changed monitor evidence = %+v", got)
			}
		})
	}
}
