package mcpdiag

import (
	"context"
	"crypto/sha256"
	"debug/buildinfo"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"runtime/debug"
	"sort"
	"strings"
	"sync"
	"time"

	"gotobot/internal/media"
)

const (
	maxReleaseMetadata  = 1 << 20
	maxExecutableBytes  = 512 << 20
	maxRuntimeFileBytes = 64 << 20
)

var (
	commitPattern                               = regexp.MustCompile(`^[0-9a-f]{40}$`)
	releaseVersionPattern                       = regexp.MustCompile(`^v(?:0|[1-9][0-9]*)\.(?:0|[1-9][0-9]*)\.(?:0|[1-9][0-9]*)$`)
	shaPattern                                  = regexp.MustCompile(`^[0-9a-f]{64}$`)
	runningExecutableOnce                       sync.Once
	runningExecutablePath, runningExecutableSHA string
)

type releaseEvidence struct {
	State     string
	Version   string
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
	SchemaVersion  int    `json:"schema_version"`
	ReleaseVersion string `json:"release_version"`
	ReleaseID      string `json:"release_id"`
	BuildCommit    string `json:"build_commit"`
	Platform       struct {
		OS   string `json:"os"`
		Arch string `json:"arch"`
		CGO  *bool  `json:"cgo"`
	} `json:"platform"`
	Binaries     map[string]releaseBinary `json:"binaries"`
	RuntimeFiles []releaseRuntimeFile     `json:"runtime_files"`
}

type releaseProvenance struct {
	SchemaVersion  int               `json:"schema_version"`
	ReleaseVersion string            `json:"release_version"`
	ReleaseID      string            `json:"release_id"`
	BuildCommit    string            `json:"build_commit"`
	ManifestSHA256 string            `json:"manifest_sha256"`
	BinarySHA256   map[string]string `json:"binary_sha256"`
}

type releaseRuntimeFile struct {
	Path   string `json:"path"`
	SHA256 string `json:"sha256"`
}

type runtimeBinarySpec struct {
	filename    string
	manifestKey string
	commandPath string
}

var runtimeBinaries = map[string]runtimeBinarySpec{
	"gotobot":        {filename: "gotobot", manifestKey: "go/gotobot", commandPath: "gotobot/cmd/gotobot"},
	"gotorelay-mcp":  {filename: "gotorelay-mcp", manifestKey: "go/gotorelay-mcp", commandPath: "gotorelay/mcp/cmd/gotorelay-mcp"},
	"gotorelay-data": {filename: "gotorelay-data", manifestKey: "go/gotorelay-data", commandPath: "gotobot/cmd/gotorelay-data"},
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
	return verifyRuntimeComponentReleaseDigest(executable, digest, revision, modified, platformOK, "go/gotobot", "gotobot/cmd/gotobot")
}

func verifyRuntimeComponentReleaseDigest(executable, digest, revision string, modified *bool, platformOK bool, binaryKey, commandPath string) releaseEvidence {
	out := releaseEvidence{State: "unavailable", ReleaseID: "unknown", SHA256: "unknown"}
	if executable == "" || !filepath.IsAbs(executable) {
		return out
	}
	if shaPattern.MatchString(digest) {
		out.SHA256 = digest
	}
	if out.SHA256 == "unknown" {
		return out
	}
	verified, err := verifiedReleaseManifest(releaseRoot(executable), revision)
	if errors.Is(err, os.ErrNotExist) {
		return out
	}
	out.State = "invalid"
	if err != nil {
		return out
	}
	if !commitPattern.MatchString(revision) || modified == nil || *modified || !platformOK {
		return out
	}
	manifest := verified.manifest
	binary, ok := manifest.Binaries[binaryKey]
	if !ok || binary.CommandPath != commandPath || binary.Revision != revision || binary.Modified == nil || *binary.Modified || binary.OS != "linux" || binary.Arch != "amd64" || !shaPattern.MatchString(binary.SHA256) || binary.SHA256 != out.SHA256 {
		return out
	}
	if verified.provenance.BinarySHA256[binaryKey] != out.SHA256 {
		return out
	}
	out.State, out.Version, out.ReleaseID = "verified", manifest.ReleaseVersion, manifest.ReleaseID
	return out
}

func runtimeBuildInfo(component string) (string, *debug.BuildInfo, bool) {
	executable, err := os.Executable()
	if err != nil || !filepath.IsAbs(executable) {
		return "", nil, false
	}
	if component == "gotobot" {
		info, ok := debug.ReadBuildInfo()
		return executable, info, ok
	}
	spec, ok := runtimeBinaries[component]
	if !ok {
		return "", nil, false
	}
	path := filepath.Join(filepath.Dir(executable), spec.filename)
	info, err := buildinfo.ReadFile(path)
	return path, info, err == nil
}

func runtimeBinaryEvidence(component, executable string, info *debug.BuildInfo) releaseEvidence {
	out := releaseEvidence{State: "unavailable", Version: "unknown", ReleaseID: "unknown", SHA256: "unknown"}
	spec, ok := runtimeBinaries[component]
	if !ok || executable == "" || info == nil {
		return out
	}
	revision := ""
	var modified *bool
	cleanPlatform := info.Path == spec.commandPath && runtime.GOOS == "linux" && runtime.GOARCH == "amd64"
	for _, setting := range info.Settings {
		switch setting.Key {
		case "vcs.revision":
			revision = setting.Value
		case "vcs.modified":
			value := strings.EqualFold(setting.Value, "true")
			modified = &value
		case "CGO_ENABLED":
			cleanPlatform = cleanPlatform && setting.Value == "0"
		}
	}
	digestPath := executable
	if component == "gotobot" && runtime.GOOS == "linux" {
		// Hash the running inode, even if its installation path was replaced.
		digestPath = "/proc/self/exe"
	}
	digest, err := executableSHA(digestPath)
	if err != nil {
		return out
	}
	out.SHA256 = digest
	verified := verifyRuntimeComponentReleaseDigest(executable, digest, revision, modified, cleanPlatform, spec.manifestKey, spec.commandPath)
	return verified
}

func runtimeMonitorVersion() ComponentVersion {
	now := time.Now().UTC()
	out := ComponentVersion{Component: "monitor", ParentComponent: "gotobot", State: "unavailable", Version: "unknown", Commit: "unknown", ReleaseID: "unknown", ArtifactSHA256: "unknown", Source: "not_in_release_manifest", ObservedAt: now}
	parent := RuntimeComponentVersion("gotobot")
	if parent.ReleaseID == "unknown" || parent.Version == "unknown" {
		return out
	}
	executable, err := os.Executable()
	if err != nil || !filepath.IsAbs(executable) {
		return out
	}
	root := releaseRoot(executable)
	verified, err := verifiedReleaseManifest(root, parent.Commit)
	if err != nil {
		out.State, out.Source = "mismatch", "release_manifest_invalid"
		return out
	}
	files := make([]releaseRuntimeFile, 0, 8)
	for _, file := range verified.manifest.RuntimeFiles {
		if strings.HasPrefix(filepath.ToSlash(file.Path), "monitor/") {
			files = append(files, file)
		}
	}
	if len(files) == 0 {
		return out
	}
	sort.Slice(files, func(i, j int) bool { return files[i].Path < files[j].Path })
	h := sha256.New()
	for _, file := range files {
		clean := filepath.Clean(filepath.FromSlash(file.Path))
		if filepath.IsAbs(clean) || clean == "." || clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) || !strings.HasPrefix(filepath.ToSlash(clean), "monitor/") || !shaPattern.MatchString(file.SHA256) {
			out.State, out.Source = "mismatch", "release_manifest_invalid"
			return out
		}
		digest, err := regularFileSHA(filepath.Join(root, clean), maxRuntimeFileBytes)
		if err != nil || digest != file.SHA256 {
			out.State, out.Source = "mismatch", "runtime_file_hash_mismatch"
			return out
		}
		_, _ = fmt.Fprintf(h, "%s\x00%s\n", filepath.ToSlash(clean), digest)
	}
	out.State, out.Version, out.Commit, out.ReleaseID = "verified", verified.manifest.ReleaseVersion, verified.manifest.BuildCommit, verified.manifest.ReleaseID
	out.ArtifactSHA256, out.Source = hex.EncodeToString(h.Sum(nil)), "verified_release_manifest+runtime_files"
	return out
}

func regularFileSHA(path string, maxBytes int64) (string, error) {
	st, err := os.Lstat(path)
	if err != nil || !st.Mode().IsRegular() || st.Size() > maxBytes {
		return "", errors.New("invalid runtime file")
	}
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	opened, err := f.Stat()
	if err != nil || !os.SameFile(st, opened) || !opened.Mode().IsRegular() {
		return "", errors.New("runtime file changed while opening")
	}
	h := sha256.New()
	n, err := media.CopyStream(context.Background(), h, io.LimitReader(f, maxBytes+1))
	if err != nil || n > maxBytes || n != st.Size() {
		return "", errors.New("runtime file unreadable or changed")
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func EmbeddedComponentVersion(component string, parent ComponentVersion) ComponentVersion {
	out := ComponentVersion{Component: component, ParentComponent: "gotobot", State: "embedded_version_unverified", Version: "unknown", Commit: "unknown", ReleaseID: "unknown", ArtifactSHA256: "unknown", Source: "embedded_in_gotobot", ObservedAt: time.Now().UTC()}
	if parent.State == "verified" && parent.Version != "unknown" && parent.ReleaseID != "unknown" {
		out.State, out.Version, out.Commit, out.ReleaseID, out.ArtifactSHA256 = "embedded", parent.Version, parent.Commit, parent.ReleaseID, parent.ArtifactSHA256
		out.Source = "verified_parent_release_manifest"
	}
	return out
}

type verifiedRelease struct {
	manifest   releaseManifest
	provenance releaseProvenance
}

func verifiedReleaseManifest(root, revision string) (verifiedRelease, error) {
	out := verifiedRelease{}
	if !commitPattern.MatchString(revision) {
		return out, errors.New("invalid runtime commit")
	}
	manifestRaw, err := readReleaseMetadata(root, "MANIFEST.json")
	if err != nil {
		return out, err
	}
	provenanceRaw, err := readReleaseMetadata(root, "PROVENANCE.json")
	if err != nil {
		return out, err
	}
	commitRaw, err := readReleaseMetadata(root, "COMMIT")
	if err != nil {
		return out, err
	}
	var manifest releaseManifest
	if json.Unmarshal(manifestRaw, &manifest) != nil || manifest.SchemaVersion != 1 || !releaseVersionPattern.MatchString(manifest.ReleaseVersion) || manifest.BuildCommit != revision || manifest.ReleaseID != "gotorelay-"+revision[:12] || manifest.Platform.OS != "linux" || manifest.Platform.Arch != "amd64" || manifest.Platform.CGO == nil || *manifest.Platform.CGO || strings.TrimSpace(string(commitRaw)) != revision {
		return out, errors.New("release manifest does not match runtime commit")
	}
	var provenance releaseProvenance
	manifestSHA := sha256.Sum256(manifestRaw)
	if json.Unmarshal(provenanceRaw, &provenance) != nil || provenance.SchemaVersion != 1 || provenance.ReleaseVersion != manifest.ReleaseVersion || provenance.BuildCommit != revision || provenance.ReleaseID != manifest.ReleaseID || provenance.ManifestSHA256 != hex.EncodeToString(manifestSHA[:]) {
		return out, errors.New("release provenance does not match manifest")
	}
	for key, binary := range manifest.Binaries {
		if !shaPattern.MatchString(binary.SHA256) || provenance.BinarySHA256[key] != binary.SHA256 {
			return out, errors.New("release binary hashes do not match provenance")
		}
	}
	return verifiedRelease{manifest: manifest, provenance: provenance}, nil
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
