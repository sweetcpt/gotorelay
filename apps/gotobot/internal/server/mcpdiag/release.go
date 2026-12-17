package mcpdiag

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"runtime/debug"
	"strings"
	"sync"

	"gotobot/internal/media"
)

const (
	maxReleaseMetadata = 1 << 20
	maxExecutableBytes = 512 << 20
)

var (
	commitPattern                               = regexp.MustCompile(`^[0-9a-f]{40}$`)
	shaPattern                                  = regexp.MustCompile(`^[0-9a-f]{64}$`)
	runningExecutableOnce                       sync.Once
	runningExecutablePath, runningExecutableSHA string
)

type releaseEvidence struct {
	State     string
	ReleaseID string
	SHA256    string
}

type releaseBinary struct {
	CommandPath string `json:"command_path"`
	Revision    string `json:"vcs_revision"`
	Modified    *bool  `json:"vcs_modified"`
	SHA256      string `json:"sha256"`
	OS          string `json:"goos"`
	Arch        string `json:"goarch"`
}

type releaseManifest struct {
	SchemaVersion int    `json:"schema_version"`
	ReleaseID     string `json:"release_id"`
	BuildCommit   string `json:"build_commit"`
	Platform      struct {
		OS   string `json:"os"`
		Arch string `json:"arch"`
		CGO  *bool  `json:"cgo"`
	} `json:"platform"`
	Binaries map[string]releaseBinary `json:"binaries"`
}

type releaseProvenance struct {
	SchemaVersion  int               `json:"schema_version"`
	ReleaseID      string            `json:"release_id"`
	BuildCommit    string            `json:"build_commit"`
	ManifestSHA256 string            `json:"manifest_sha256"`
	BinarySHA256   map[string]string `json:"binary_sha256"`
}

// Metadata is read only from fixed filenames beside the running executable,
// or from the parent of a staged release's go/ directory. No request or
// manifest field can select a filesystem path.
func releaseRoot(executable string) string {
	dir := filepath.Dir(executable)
	if filepath.Base(dir) == "go" {
		return filepath.Dir(dir)
	}
	return dir
}

func readReleaseMetadata(root, name string) ([]byte, error) {
	path := filepath.Join(root, name)
	st, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !st.Mode().IsRegular() || st.Size() > maxReleaseMetadata {
		return nil, errors.New("invalid release metadata file")
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	opened, err := f.Stat()
	if err != nil || !os.SameFile(st, opened) || !opened.Mode().IsRegular() {
		return nil, errors.New("release metadata changed while opening")
	}
	b, err := io.ReadAll(io.LimitReader(f, maxReleaseMetadata+1))
	if err != nil || len(b) > maxReleaseMetadata {
		return nil, errors.New("release metadata exceeds limit or is unreadable")
	}
	return b, nil
}

func executableSHA(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() || st.Size() > maxExecutableBytes {
		return "", errors.New("invalid running executable")
	}
	h := sha256.New()
	n, err := media.CopyStream(context.Background(), h, io.LimitReader(f, maxExecutableBytes+1))
	if err != nil || n > maxExecutableBytes || n != st.Size() {
		return "", errors.New("running executable unreadable or changed")
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func verifyRuntimeRelease(executable, digestPath, revision string, modified *bool, platformOK bool) releaseEvidence {
	digest, _ := executableSHA(digestPath)
	return verifyRuntimeReleaseDigest(executable, digest, revision, modified, platformOK)
}

func verifyRuntimeReleaseDigest(executable, digest, revision string, modified *bool, platformOK bool) releaseEvidence {
	out := releaseEvidence{State: "unavailable", ReleaseID: "unknown", SHA256: "unknown"}
	if executable == "" || !filepath.IsAbs(executable) {
		return out
	}
	if shaPattern.MatchString(digest) {
		out.SHA256 = digest
	}
	root := releaseRoot(executable)
	manifestRaw, err := readReleaseMetadata(root, "MANIFEST.json")
	if errors.Is(err, os.ErrNotExist) {
		return out
	}
	out.State = "invalid"
	if err != nil || out.SHA256 == "unknown" || !commitPattern.MatchString(revision) || modified == nil || *modified || !platformOK {
		return out
	}
	var manifest releaseManifest
	if json.Unmarshal(manifestRaw, &manifest) != nil || manifest.SchemaVersion != 1 || manifest.BuildCommit != revision || manifest.ReleaseID != "gotorelay-"+revision[:12] || manifest.Platform.OS != "linux" || manifest.Platform.Arch != "amd64" || manifest.Platform.CGO == nil || *manifest.Platform.CGO {
		return out
	}
	binary, ok := manifest.Binaries["go/gotobot"]
	if !ok || binary.CommandPath != "gotobot/cmd/gotobot" || binary.Revision != revision || binary.Modified == nil || *binary.Modified || binary.OS != "linux" || binary.Arch != "amd64" || !shaPattern.MatchString(binary.SHA256) || binary.SHA256 != out.SHA256 {
		return out
	}
	commitRaw, err := readReleaseMetadata(root, "COMMIT")
	if err != nil || strings.TrimSpace(string(commitRaw)) != revision {
		return out
	}
	provenanceRaw, err := readReleaseMetadata(root, "PROVENANCE.json")
	if err != nil {
		return out
	}
	var provenance releaseProvenance
	manifestSHA := sha256.Sum256(manifestRaw)
	if json.Unmarshal(provenanceRaw, &provenance) != nil || provenance.SchemaVersion != 1 || provenance.BuildCommit != revision || provenance.ReleaseID != manifest.ReleaseID || provenance.ManifestSHA256 != hex.EncodeToString(manifestSHA[:]) || provenance.BinarySHA256["go/gotobot"] != out.SHA256 {
		return out
	}
	out.State, out.ReleaseID = "verified", manifest.ReleaseID
	return out
}

func runtimeReleaseEvidence(revision string, modified *bool) releaseEvidence {
	runningExecutableOnce.Do(func() {
		exe, _ := os.Executable()
		digestPath := exe
		if runtime.GOOS == "linux" {
			// Hash the running inode, even if the installation path was replaced.
			digestPath = "/proc/self/exe"
		}
		runningExecutablePath = exe
		runningExecutableSHA, _ = executableSHA(digestPath)
	})
	cleanPlatform := false
	if info, ok := debug.ReadBuildInfo(); ok && info.Path == "gotobot/cmd/gotobot" && runtime.GOOS == "linux" && runtime.GOARCH == "amd64" {
		for _, setting := range info.Settings {
			if setting.Key == "CGO_ENABLED" && setting.Value == "0" {
				cleanPlatform = true
			}
		}
	}
	// The running image digest is immutable, but read the bounded manifest
	// anew so replacement/tampering after the first probe is detectable.
	return verifyRuntimeReleaseDigest(runningExecutablePath, runningExecutableSHA, revision, modified, cleanPlatform)
}
