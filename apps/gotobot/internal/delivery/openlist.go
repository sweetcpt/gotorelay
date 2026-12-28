package delivery

import (
	"bytes"
	"context"
	"crypto/md5"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"gotobot/internal/media"
	"gotobot/internal/scheduler"
	"hash"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"gotobot/internal/scheduler/tasks"
)

const (
	defaultOpenListAPITimeout    = 120 * time.Second
	defaultOpenListUploadTimeout = 30 * time.Minute
	defaultOpenListMaxRespBytes  = 4 * 1024 * 1024
	defaultOpenListConcurrency   = 2
	maxOpenListConcurrency       = 4
	openListSampleBytes          = 1024
)

// OpenListTargetConfig configures one OpenList storage destination.
type OpenListTargetConfig struct {
	ID             string
	DisplayName    string
	BaseURL        string
	PublicBaseURL  string // browser/VLC-accessible public entry; falls back to BaseURL when empty
	MountPath      string
	AccountID      string
	Token          string
	VerifyMode     string // "auto" (default), "hash", "range", "size"
	MaxConcurrency int
	APITimeout     time.Duration
	UploadTimeout  time.Duration
}

// OpenListUploader streams media files to configured OpenList targets and
// verifies remote path, size, and bounded Range samples before returning a
// durable receipt.
type OpenListUploader struct {
	mu                 sync.RWMutex
	Targets            map[string]OpenListTargetConfig
	TokenRoot          string
	CredentialResolver CredentialResolver
	HTTPClient         *http.Client
	MaxResponseBytes   int64
}

func NewOpenListUploader(tokenRoot string, resolver CredentialResolver, targets ...OpenListTargetConfig) *OpenListUploader {
	u := &OpenListUploader{
		Targets:            make(map[string]OpenListTargetConfig, len(targets)),
		TokenRoot:          strings.TrimSpace(tokenRoot),
		CredentialResolver: resolver,
		MaxResponseBytes:   defaultOpenListMaxRespBytes,
	}
	for _, t := range targets {
		u.SetTarget(t)
	}
	return u
}

func (u *OpenListUploader) SetTarget(target OpenListTargetConfig) {
	if u == nil {
		return
	}
	id := strings.TrimSpace(target.ID)
	if id == "" {
		return
	}
	target.ID = id
	target.BaseURL = strings.TrimRight(strings.TrimSpace(target.BaseURL), "/")
	target.PublicBaseURL = strings.TrimRight(strings.TrimSpace(target.PublicBaseURL), "/")
	if strings.TrimSpace(target.MountPath) == "" {
		target.MountPath = "/"
	}
	if strings.TrimSpace(target.AccountID) == "" {
		target.AccountID = id
	}
	if strings.TrimSpace(target.VerifyMode) == "" {
		target.VerifyMode = "auto"
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.Targets == nil {
		u.Targets = make(map[string]OpenListTargetConfig)
	}
	u.Targets[id] = target
}

func (u *OpenListUploader) DeleteTarget(id string) {
	if u == nil {
		return
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	delete(u.Targets, strings.TrimSpace(id))
}

func (u *OpenListUploader) TargetIDs() []string {
	if u == nil {
		return nil
	}
	u.mu.RLock()
	defer u.mu.RUnlock()
	ids := make([]string, 0, len(u.Targets))
	for id := range u.Targets {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return ids
}

func (u *OpenListUploader) Upload(ctx context.Context, req Request) (Result, error) {
	if u == nil {
		return Result{}, errors.New("openlist uploader is not configured")
	}
	if req.Platform != tasks.PlatformOpenList {
		return Result{}, fmt.Errorf("openlist uploader received unsupported platform %q", req.Platform)
	}
	release, err := scheduler.Shared.Acquire(ctx, scheduler.TransferWeight)
	if err != nil {
		return Result{}, err
	}
	defer release()
	targetID := strings.TrimSpace(req.AccountID)
	if targetID == "" {
		return Result{}, errors.New("openlist target id is required")
	}
	target, ok := u.getTarget(targetID)
	if !ok {
		return Result{}, fmt.Errorf("openlist target %q is not configured", targetID)
	}
	if err := validateOpenListBaseURL(target.BaseURL); err != nil {
		return Result{}, err
	}
	token, cleanup, err := u.resolveToken(ctx, target)
	if cleanup != nil {
		defer cleanup()
	}
	if err != nil {
		return Result{}, err
	}

	files, err := ValidateRegularFiles(req.Files)
	if err != nil {
		return Result{}, err
	}
	remoteDir := buildOpenListRemoteDir(target.MountPath, req)
	if err := u.ensureDir(ctx, target, token, remoteDir); err != nil {
		return Result{}, err
	}

	concurrency := target.MaxConcurrency
	if concurrency <= 0 {
		concurrency = defaultOpenListConcurrency
	}
	if concurrency > maxOpenListConcurrency {
		concurrency = maxOpenListConcurrency
	}
	if len(files) < concurrency {
		concurrency = len(files)
	}

	type fileOutcome struct {
		remotePath string
		mode       string
		sign       string
		err        error
	}
	outcomes := make([]fileOutcome, len(files))
	sem := make(chan struct{}, concurrency)
	var wg sync.WaitGroup
	for i, localPath := range files {
		wg.Add(1)
		go func(idx int, pathOnDisk string) {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
				defer func() { <-sem }()
			case <-ctx.Done():
				outcomes[idx] = fileOutcome{err: ctx.Err()}
				return
			}
			remotePath, mode, sign, upErr := u.uploadAndVerifyOne(ctx, target, token, remoteDir, pathOnDisk)
			outcomes[idx] = fileOutcome{remotePath: remotePath, mode: mode, sign: sign, err: upErr}
		}(i, localPath)
	}
	wg.Wait()

	var verifiedModes []string
	var remotePaths []string
	reconcilePaths := make([]string, len(outcomes))
	hasReconcilePath := false
	var firstErr, uncertainErr, conflictErr error
	for index, out := range outcomes {
		if strings.TrimSpace(out.remotePath) != "" {
			reconcilePaths[index] = out.remotePath
			hasReconcilePath = true
		}
		if out.err != nil {
			if firstErr == nil {
				firstErr = out.err
			}
			if uncertainErr == nil && IsUncertain(out.err) {
				uncertainErr = out.err
			}
			if conflictErr == nil && errors.Is(out.err, errOpenListConflict) {
				conflictErr = out.err
			}
			continue
		}
		remotePaths = append(remotePaths, out.remotePath)
		verifiedModes = append(verifiedModes, out.mode)
	}
	if firstErr != nil {
		if uncertainErr != nil {
			if hasReconcilePath {
				return Result{RemotePaths: append([]string(nil), reconcilePaths...)}, uncertainErr
			}
			return Result{}, uncertainErr
		}
		if conflictErr != nil {
			return Result{}, conflictErr
		}
		if len(remotePaths) > 0 {
			return Result{RemotePaths: append([]string(nil), reconcilePaths...)}, NewUncertainError("OpenList multi-file delivery was partially uploaded; reconcile remote files before retrying")
		}
		return Result{}, firstErr
	}

	remoteState := "verified:range_sample"
	allHash := true
	for _, m := range verifiedModes {
		if m == "size_only" {
			remoteState = "verified:size_only"
			allHash = false
			break
		}
		if !strings.HasPrefix(m, "hash:") && !strings.HasPrefix(m, "verified:hash") {
			allHash = false
		}
	}
	if remoteState != "verified:size_only" && allHash {
		remoteState = "verified:hash"
	}
	extID := remotePaths[0]
	if len(remotePaths) > 1 {
		extID = fmt.Sprintf("%s (%d files)", remoteDir, len(remotePaths))
	}
	extURL := target.BaseURL + escapeOpenListPath(remotePaths[0])
	if len(remotePaths) > 1 {
		extURL = target.BaseURL + escapeOpenListPath(remoteDir)
	}
	webPath := remotePaths[0]
	if len(remotePaths) > 1 {
		webPath = remoteDir
	}
	webURL := openListWebURL(target, webPath)
	fileLinks := make([]tasks.OpenListFileLink, 0, len(outcomes))
	for _, out := range outcomes {
		if out.err != nil || strings.TrimSpace(out.remotePath) == "" || strings.TrimSpace(out.sign) == "" {
			continue
		}
		fileLinks = append(fileLinks, tasks.OpenListFileLink{
			RemotePath: out.remotePath,
			DirectURL:  openListDirectURL(target, out.remotePath, out.sign),
		})
	}
	return Result{
		ExternalID:        extID,
		ExternalURL:       extURL,
		RemotePaths:       append([]string(nil), remotePaths...),
		RemoteState:       remoteState,
		OpenListWebURL:    webURL,
		OpenListFiles:     fileLinks,
		ReceiptVerifiedAt: time.Now().UTC(),
	}, nil
}

var errOpenListConflict = errors.New("openlist remote file conflict")

func (u *OpenListUploader) getTarget(id string) (OpenListTargetConfig, bool) {
	u.mu.RLock()
	defer u.mu.RUnlock()
	t, ok := u.Targets[id]
	return t, ok
}

func (u *OpenListUploader) resolveToken(ctx context.Context, target OpenListTargetConfig) (string, func(), error) {
	if tok := strings.TrimSpace(target.Token); tok != "" {
		return tok, nil, nil
	}
	accountID := strings.TrimSpace(target.AccountID)
	if accountID == "" {
		accountID = target.ID
	}
	if u.CredentialResolver == nil && strings.TrimSpace(u.TokenRoot) == "" {
		return "", nil, errors.New("openlist token is not configured")
	}
	path, cleanup, err := resolveCredential(ctx, u.CredentialResolver, u.TokenRoot, accountID, ".token")
	if err != nil {
		return "", cleanup, fmt.Errorf("openlist token unavailable: %w", err)
	}
	raw, readErr := media.ReadBoundedFile(path, 1024*1024)
	if readErr != nil {
		return "", cleanup, fmt.Errorf("read openlist token: %w", readErr)
	}
	tok := strings.TrimSpace(string(raw))
	if tok == "" {
		return "", cleanup, errors.New("openlist token is empty")
	}
	return tok, cleanup, nil
}

func (u *OpenListUploader) uploadAndVerifyOne(ctx context.Context, target OpenListTargetConfig, token, remoteDir, localPath string) (string, string, string, error) {
	info, err := os.Stat(localPath)
	if err != nil {
		return "", "", "", fmt.Errorf("stat local file: %w", err)
	}
	if !info.Mode().IsRegular() || info.Size() <= 0 {
		return "", "", "", fmt.Errorf("invalid media file size for %s", filepath.Base(localPath))
	}
	localSize := info.Size()
	fileName := sanitizeOpenListSegment(filepath.Base(localPath))
	if fileName == "" {
		return "", "", "", errors.New("invalid local filename")
	}
	remotePath := joinOpenListPOSIX(remoteDir, fileName)

	// Pre-upload check: refuse silent overwrite of same-name different-content files,
	// and idempotently accept exact matches when reconciling an uncertain retry.
	existing, found, err := u.fsGet(ctx, target, token, remotePath)
	if err != nil {
		return remotePath, "", "", err
	}
	if found {
		if existing.Size != localSize {
			return remotePath, "", "", fmt.Errorf("%w: remote file %s already exists with size %d (local %d)", errOpenListConflict, remotePath, existing.Size, localSize)
		}
		// An existing object is never treated as the same file on size plus a
		// 1 KiB sample alone. Only a driver-provided content hash can prove
		// identity; otherwise keep the object and freeze the delivery.
		mode, sign, verErr := verifyPreexistingContent(existing, remotePath, localPath, localSize)
		if verErr != nil {
			return remotePath, "", "", verErr
		}
		return remotePath, mode, sign, nil
	}

	// Stream directly from *os.File without buffering the whole file in memory.
	if err := u.putStream(ctx, target, token, remotePath, localPath, localSize); err != nil {
		return remotePath, "", "", NewUncertainError(fmt.Sprintf("openlist upload interrupted or unconfirmed (%v); reconcile remote file before retry", err))
	}

	mode, sign, err := u.verifyUploadedFile(ctx, target, token, remoteDir, fileName, remotePath, localPath, localSize)
	if err != nil {
		return remotePath, "", "", NewUncertainError(fmt.Sprintf("openlist post-upload verification incomplete (%v); reconcile before retry", err))
	}
	return remotePath, mode, sign, nil
}

type openListAPIResponse struct {
	Code    int             `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data"`
}

type openListFSListData struct {
	Content []openListFSEntry `json:"content"`
}

type openListFSEntry struct {
	Name  string `json:"name"`
	Size  int64  `json:"size"`
	IsDir bool   `json:"is_dir"`
}

type openListFSGetData struct {
	Name       string            `json:"name"`
	Path       string            `json:"path"`
	Size       int64             `json:"size"`
	IsDir      bool              `json:"is_dir"`
	Sign       string            `json:"sign"`
	HashInfo   map[string]string `json:"hash_info"`
	HashInfoSt string            `json:"hashinfo"`
}

func (u *OpenListUploader) httpClient() *http.Client {
	if u.HTTPClient != nil {
		return u.HTTPClient
	}
	return &http.Client{
		CheckRedirect: func(_ *http.Request, via []*http.Request) error {
			if len(via) >= 3 {
				return errors.New("too many redirects")
			}
			return nil
		},
	}
}

func (u *OpenListUploader) maxRespBytes() int64 {
	if u.MaxResponseBytes > 0 {
		return u.MaxResponseBytes
	}
	return defaultOpenListMaxRespBytes
}

func (u *OpenListUploader) apiTimeout(target OpenListTargetConfig) time.Duration {
	if target.APITimeout > 0 {
		return target.APITimeout
	}
	return defaultOpenListAPITimeout
}

func (u *OpenListUploader) uploadTimeout(target OpenListTargetConfig) time.Duration {
	if target.UploadTimeout > 0 {
		return target.UploadTimeout
	}
	return defaultOpenListUploadTimeout
}

func (u *OpenListUploader) callJSON(ctx context.Context, target OpenListTargetConfig, token, endpoint string, payload any, out any) (int, error) {
	rawReq, err := json.Marshal(payload)
	if err != nil {
		return 0, err
	}
	reqCtx, cancel := context.WithTimeout(ctx, u.apiTimeout(target))
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, target.BaseURL+endpoint, bytes.NewReader(rawReq))
	if err != nil {
		return 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", token)
	resp, err := u.httpClient().Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, u.maxRespBytes()+1))
	if err != nil {
		return resp.StatusCode, err
	}
	if int64(len(body)) > u.maxRespBytes() {
		return resp.StatusCode, errors.New("openlist response exceeded size limit")
	}
	if resp.StatusCode != http.StatusOK {
		return resp.StatusCode, fmt.Errorf("openlist HTTP %d", resp.StatusCode)
	}
	var envelope openListAPIResponse
	if err := json.Unmarshal(body, &envelope); err != nil {
		return resp.StatusCode, errors.New("invalid openlist JSON response")
	}
	if envelope.Code != 200 {
		return envelope.Code, fmt.Errorf("openlist api code=%d message=%s", envelope.Code, sanitizeOpenListMessage(envelope.Message))
	}
	if out != nil && len(envelope.Data) > 0 && string(envelope.Data) != "null" {
		if err := json.Unmarshal(envelope.Data, out); err != nil {
			return envelope.Code, errors.New("invalid openlist response data")
		}
	}
	return envelope.Code, nil
}

func (u *OpenListUploader) ensureDir(ctx context.Context, target OpenListTargetConfig, token, remoteDir string) error {
	_, err := u.callJSON(ctx, target, token, "/api/fs/mkdir", map[string]string{"path": remoteDir}, nil)
	return err
}

func (u *OpenListUploader) fsGet(ctx context.Context, target OpenListTargetConfig, token, remotePath string) (openListFSGetData, bool, error) {
	var data openListFSGetData
	code, err := u.callJSON(ctx, target, token, "/api/fs/get", map[string]string{"path": remotePath, "password": ""}, &data)
	if err != nil {
		if code == 404 || strings.Contains(strings.ToLower(err.Error()), "object not found") {
			return openListFSGetData{}, false, nil
		}
		return openListFSGetData{}, false, err
	}
	return data, true, nil
}

func (u *OpenListUploader) putStream(ctx context.Context, target OpenListTargetConfig, token, remotePath, localPath string, localSize int64) error {
	f, err := os.Open(localPath)
	if err != nil {
		return err
	}
	defer f.Close()

	upCtx, cancel := context.WithTimeout(ctx, u.uploadTimeout(target))
	defer cancel()

	req, err := http.NewRequestWithContext(upCtx, http.MethodPut, target.BaseURL+"/api/fs/put", &contextCancelReader{ctx: upCtx, r: f})
	if err != nil {
		return err
	}
	req.ContentLength = localSize
	req.Header.Set("Authorization", token)
	req.Header.Set("File-Path", url.PathEscape(remotePath))
	req.Header.Set("Content-Type", "application/octet-stream")
	req.Header.Set("As-Task", "false")

	resp, err := u.httpClient().Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, u.maxRespBytes()+1))
	if err != nil {
		return err
	}
	if int64(len(body)) > u.maxRespBytes() {
		return errors.New("openlist upload response exceeded size limit")
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("openlist upload HTTP %d", resp.StatusCode)
	}
	var envelope openListAPIResponse
	if err := json.Unmarshal(body, &envelope); err != nil {
		return errors.New("invalid openlist upload JSON response")
	}
	if envelope.Code != 200 {
		return fmt.Errorf("openlist upload code=%d message=%s", envelope.Code, sanitizeOpenListMessage(envelope.Message))
	}
	return nil
}

func (u *OpenListUploader) verifyUploadedFile(ctx context.Context, target OpenListTargetConfig, token, remoteDir, fileName, remotePath, localPath string, localSize int64) (string, string, error) {
	var listData openListFSListData
	if _, err := u.callJSON(ctx, target, token, "/api/fs/list", map[string]any{
		"path":     remoteDir,
		"password": "",
		"page":     1,
		"per_page": 200,
		"refresh":  true,
	}, &listData); err != nil {
		return "", "", err
	}
	matched := false
	for _, entry := range listData.Content {
		if entry.Name == fileName {
			if entry.Size != localSize {
				return "", "", fmt.Errorf("remote list size mismatch (%d != %d)", entry.Size, localSize)
			}
			matched = true
			break
		}
	}
	if !matched {
		return "", "", errors.New("remote file missing from refreshed directory listing")
	}

	getData, found, err := u.fsGet(ctx, target, token, remotePath)
	if err != nil {
		return "", "", err
	}
	if !found {
		return "", "", errors.New("remote file missing from /api/fs/get")
	}
	if getData.Name != "" && getData.Name != fileName {
		return "", "", fmt.Errorf("remote filename mismatch (%q != %q)", getData.Name, fileName)
	}
	if getData.Path != "" && getData.Path != remotePath && getData.Path != "/"+strings.TrimLeft(remotePath, "/") {
		return "", "", fmt.Errorf("remote path mismatch (%q != %q)", getData.Path, remotePath)
	}
	if getData.Size != localSize {
		return "", "", fmt.Errorf("remote size mismatch (%d != %d)", getData.Size, localSize)
	}
	return u.verifyExistingContent(ctx, target, getData, remotePath, localPath, localSize)
}

type openListHashState int

const (
	openListHashUnavailable openListHashState = iota
	openListHashMatch
	openListHashMismatch
)

// OpenList exposes driver hashes through hash_info (and its string form
// hashinfo) on /api/fs/get. Recognized names follow OpenList's HashType
// registry; aliases are normalized before comparison.
var openListHashAlgorithms = []struct {
	name  string
	width int
	new   func() hash.Hash
}{
	{name: "sha256", width: 64, new: sha256.New},
	{name: "sha1", width: 40, new: sha1.New},
	{name: "md5", width: 32, new: md5.New},
}

func normalizeOpenListHashName(raw string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	s = strings.ReplaceAll(s, "-", "")
	s = strings.ReplaceAll(s, "_", "")
	return strings.ReplaceAll(s, " ", "")
}

func openListRemoteHashes(meta openListFSGetData) map[string]string {
	result := make(map[string]string)
	conflict := make(map[string]bool)
	add := func(rawName, rawValue string) {
		for _, alg := range openListHashAlgorithms {
			if normalizeOpenListHashName(rawName) != alg.name {
				continue
			}
			value := strings.ToLower(strings.TrimSpace(rawValue))
			if len(value) != alg.width {
				continue
			}
			if _, err := hex.DecodeString(value); err != nil {
				continue
			}
			if previous, exists := result[alg.name]; exists && previous != value {
				// Two representations disagree: the driver hash is unusable.
				delete(result, alg.name)
				conflict[alg.name] = true
				continue
			}
			if !conflict[alg.name] {
				result[alg.name] = value
			}
		}
	}
	for name, value := range meta.HashInfo {
		add(name, value)
	}
	if raw := strings.TrimSpace(meta.HashInfoSt); raw != "" && raw != "null" {
		var parsed map[string]string
		if json.Unmarshal([]byte(raw), &parsed) == nil {
			for name, value := range parsed {
				add(name, value)
			}
		}
	}
	return result
}

func hashOpenListLocalFile(localPath string, newHash func() hash.Hash) (string, error) {
	f, err := os.Open(localPath)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := newHash()
	if _, err := media.CopyStream(context.Background(), h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func verifyOpenListHash(meta openListFSGetData, localPath string) (string, openListHashState, error) {
	remote := openListRemoteHashes(meta)
	if len(remote) == 0 {
		return "", openListHashUnavailable, nil
	}
	matched := ""
	for _, alg := range openListHashAlgorithms {
		expected, ok := remote[alg.name]
		if !ok {
			continue
		}
		actual, err := hashOpenListLocalFile(localPath, alg.new)
		if err != nil {
			return "", openListHashUnavailable, err
		}
		if actual != expected {
			return alg.name, openListHashMismatch, nil
		}
		if matched == "" {
			matched = alg.name
		}
	}
	if matched == "" {
		return "", openListHashUnavailable, nil
	}
	return matched, openListHashMatch, nil
}

// verifyPreexistingContent is the identity gate for files the uploader did not
// create in this request. Size plus a bounded Range sample is not identity:
// only a driver-provided full-content hash may turn an existing object into an
// idempotent success. Everything else conflicts or stays uncertain, and never
// authorizes an overwrite or a second upload.
func verifyPreexistingContent(meta openListFSGetData, remotePath, localPath string, localSize int64) (string, string, error) {
	if meta.IsDir {
		return "", "", fmt.Errorf("%w: remote object %s is a directory", errOpenListConflict, remotePath)
	}
	if meta.Size != localSize {
		return "", "", fmt.Errorf("%w: remote file %s has size %d (local %d)", errOpenListConflict, remotePath, meta.Size, localSize)
	}
	alg, state, err := verifyOpenListHash(meta, localPath)
	if err != nil {
		return "", "", NewUncertainError(fmt.Sprintf("openlist remote file %s could not be compared with local media: %v", remotePath, err))
	}
	switch state {
	case openListHashMatch:
		return "verified:hash:" + alg, meta.Sign, nil
	case openListHashMismatch:
		return "", "", fmt.Errorf("%w: remote file %s %s hash differs from local media", errOpenListConflict, remotePath, alg)
	default:
		return "", "", NewUncertainError(fmt.Sprintf("openlist remote file %s has no reliable driver hash; refusing to treat it as the local file", remotePath))
	}
}

// verifyExistingContent verifies a file written by this uploader. It prefers
// the driver's full-content hash; the bounded Range sample is only a weaker
// post-upload readback and size-only metadata never settles cleanup.
func (u *OpenListUploader) verifyExistingContent(ctx context.Context, target OpenListTargetConfig, meta openListFSGetData, remotePath, localPath string, localSize int64) (string, string, error) {
	mode := strings.ToLower(strings.TrimSpace(target.VerifyMode))
	if mode == "" {
		mode = "auto"
	}
	if mode == "size" {
		return "size_only", meta.Sign, nil
	}
	alg, state, err := verifyOpenListHash(meta, localPath)
	if err != nil {
		return "", "", err
	}
	switch state {
	case openListHashMatch:
		return "verified:hash:" + alg, meta.Sign, nil
	case openListHashMismatch:
		return "", "", fmt.Errorf("%w: remote file %s %s hash differs from local media", errOpenListConflict, remotePath, alg)
	}
	if mode == "hash" {
		return "", "", errors.New("openlist driver did not return a reliable content hash")
	}
	if strings.TrimSpace(meta.Sign) == "" {
		if mode == "range" {
			return "", "", errors.New("openlist file signature missing for range verification")
		}
		return "size_only", "", nil
	}
	sampleLen := int64(openListSampleBytes)
	if localSize < sampleLen {
		sampleLen = localSize
	}
	rangeEnd := sampleLen - 1
	signedURL := target.BaseURL + escapeOpenListPath("/d"+remotePath) + "?sign=" + url.QueryEscape(meta.Sign)

	reqCtx, cancel := context.WithTimeout(ctx, u.apiTimeout(target))
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, signedURL, nil)
	if err != nil {
		return "", "", err
	}
	req.Header.Set("Range", fmt.Sprintf("bytes=0-%d", rangeEnd))
	resp, err := u.httpClient().Do(req)
	if err != nil {
		return "", "", err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusPartialContent {
		if mode == "auto" && (resp.StatusCode == http.StatusOK || resp.StatusCode == http.StatusRequestedRangeNotSatisfiable || resp.StatusCode == http.StatusNotImplemented) {
			return "size_only", meta.Sign, nil
		}
		return "", "", fmt.Errorf("openlist range read returned HTTP %d", resp.StatusCode)
	}
	expectedCR := fmt.Sprintf("bytes 0-%d/%d", rangeEnd, localSize)
	if strings.TrimSpace(resp.Header.Get("Content-Range")) != expectedCR {
		return "", "", fmt.Errorf("openlist Content-Range mismatch (%q != %q)", resp.Header.Get("Content-Range"), expectedCR)
	}
	remoteSample, err := io.ReadAll(io.LimitReader(resp.Body, sampleLen+1))
	if err != nil {
		return "", "", err
	}
	if int64(len(remoteSample)) != sampleLen {
		return "", "", fmt.Errorf("openlist sample length mismatch (%d != %d)", len(remoteSample), sampleLen)
	}
	localSample, err := readFileSlice(localPath, 0, int(sampleLen))
	if err != nil {
		return "", "", err
	}
	if !bytes.Equal(localSample, remoteSample) {
		return "", "", fmt.Errorf("%w: remote sample bytes do not match local file", errOpenListConflict)
	}
	return "range_sample", meta.Sign, nil
}

type contextCancelReader struct {
	ctx context.Context
	r   io.Reader
}

func (c *contextCancelReader) Read(p []byte) (int, error) {
	if err := c.ctx.Err(); err != nil {
		return 0, err
	}
	return c.r.Read(p)
}

func readFileSlice(pathOnDisk string, offset int64, length int) ([]byte, error) {
	f, err := os.Open(pathOnDisk)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	buf := make([]byte, length)
	n, err := f.ReadAt(buf, offset)
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, err
	}
	return buf[:n], nil
}

func validateOpenListBaseURL(raw string) error {
	parsed, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
		return errors.New("invalid openlist base_url")
	}
	return nil
}

func buildOpenListRemoteDir(mountPath string, req Request) string {
	mount := "/" + strings.Trim(strings.TrimSpace(mountPath), "/")
	sub := strings.TrimSpace(req.RemoteDir)
	if sub == "" {
		sub = sanitizeOpenListSegment(req.Title)
	}
	if sub == "" {
		sub = "uploads"
	}
	parts := strings.Split(strings.ReplaceAll(sub, "\\", "/"), "/")
	clean := make([]string, 0, len(parts))
	for _, p := range parts {
		seg := sanitizeOpenListSegment(p)
		if seg != "" {
			clean = append(clean, seg)
		}
	}
	if len(clean) == 0 {
		clean = []string{"uploads"}
	}
	return joinOpenListPOSIX(mount, strings.Join(clean, "/"))
}

func joinOpenListPOSIX(base, elem string) string {
	joined := path.Clean("/" + strings.TrimLeft(base, "/") + "/" + strings.TrimLeft(elem, "/"))
	if joined == "." {
		return "/"
	}
	return joined
}

func sanitizeOpenListSegment(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" || s == "." || s == ".." {
		return ""
	}
	s = strings.Map(func(r rune) rune {
		if r < 32 || r == 127 || r == '/' || r == '\\' || r == ':' || r == '*' || r == '?' || r == '"' || r == '<' || r == '>' || r == '|' {
			return '_'
		}
		return r
	}, s)
	s = strings.Trim(s, ". ")
	if s == "" || s == "." || s == ".." {
		return ""
	}
	return s
}

func escapeOpenListPath(p string) string {
	parts := strings.Split(strings.TrimLeft(p, "/"), "/")
	for i := range parts {
		parts[i] = url.PathEscape(parts[i])
	}
	return "/" + strings.Join(parts, "/")
}

// IsPubliclyRoutableURL reports whether raw is an HTTP(S) URL whose host is
// neither empty, localhost, loopback, nor unspecified.
func IsPubliclyRoutableURL(raw string) bool {
	return isPubliclyRoutableURL(raw)
}

func isPubliclyRoutableURL(raw string) bool {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") {
		return false
	}
	host := strings.ToLower(strings.TrimSpace(u.Hostname()))
	if host == "" || host == "localhost" || strings.HasSuffix(host, ".localhost") {
		return false
	}
	if ip := net.ParseIP(host); ip != nil && (ip.IsLoopback() || ip.IsUnspecified()) {
		return false
	}
	return true
}

func publicBaseURL(target OpenListTargetConfig) string {
	if base := strings.TrimRight(strings.TrimSpace(target.PublicBaseURL), "/"); base != "" && isPubliclyRoutableURL(base) {
		return base
	}
	if base := strings.TrimRight(strings.TrimSpace(target.BaseURL), "/"); base != "" && isPubliclyRoutableURL(base) {
		return base
	}
	return ""
}

func openListWebURL(target OpenListTargetConfig, remotePath string) string {
	base := publicBaseURL(target)
	if base == "" {
		return ""
	}
	return base + escapeOpenListPath(remotePath)
}

func openListDirectURL(target OpenListTargetConfig, remotePath, sign string) string {
	base := publicBaseURL(target)
	if base == "" {
		return ""
	}
	return base + escapeOpenListPath("/d"+remotePath) + "?sign=" + url.QueryEscape(sign)
}

// ResolvePlaybackLinks refreshes the directory cache for an object uploaded
// out-of-band (for example by HLSDL rclone move) and returns its OpenList web
// entry and signed /d/ direct playback URL using the configured OpenList target
// credentials. It prefers the "openlist-tgdrive" target when present and falls
// back to the first configured target.
// PlaybackLinkError classifies ResolvePlaybackLinks failures without swallowing
// refresh errors or mixing lookup vs missing-object diagnostics.
type PlaybackLinkError struct {
	Stage   string // "refresh", "get", "missing_file", "missing_sign"
	Dir     string
	File    string
	Err     error
}

func (e *PlaybackLinkError) Error() string {
	if e == nil {
		return ""
	}
	if e.Err != nil {
		return fmt.Sprintf("openlist playback %s failed for %s: %v", e.Stage, e.File, e.Err)
	}
	return fmt.Sprintf("openlist playback %s for %s", e.Stage, e.File)
}

func (e *PlaybackLinkError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Err
}

func (u *OpenListUploader) refreshPlaybackDir(ctx context.Context, target OpenListTargetConfig, token, openListDir string) error {
	_, err := u.callJSON(ctx, target, token, "/api/fs/list", map[string]any{
		"path":     openListDir,
		"refresh":  true,
		"page":     1,
		"per_page": 1,
	}, nil)
	return err
}

func (u *OpenListUploader) ResolvePlaybackLinks(ctx context.Context, remoteDest, filename string) (string, string, error) {
	if u == nil {
		return "", "", errors.New("openlist uploader is not configured")
	}
	filename = strings.TrimSpace(filename)
	if filename == "" {
		return "", "", errors.New("filename is required")
	}
	target, ok := u.playbackTarget(remoteDest)
	if !ok {
		return "", "", errors.New("no openlist target configured")
	}
	if err := validateOpenListBaseURL(target.BaseURL); err != nil {
		return "", "", err
	}
	token, cleanup, err := u.resolveToken(ctx, target)
	if cleanup != nil {
		defer cleanup()
	}
	if err != nil {
		return "", "", err
	}
	remotePath := remoteDestPath(remoteDest)
	openListDir := joinOpenListPOSIX(target.MountPath, remotePath)
	filePath := joinOpenListPOSIX(openListDir, filename)
	webURL := openListWebURL(target, filePath)

	refreshErr := u.refreshPlaybackDir(ctx, target, token, openListDir)
	data, found, err := u.fsGet(ctx, target, token, filePath)
	if err != nil {
		if refreshErr != nil {
			return webURL, "", &PlaybackLinkError{Stage: "refresh", Dir: openListDir, File: filename, Err: fmt.Errorf("%w (lookup: %v)", refreshErr, err)}
		}
		return webURL, "", &PlaybackLinkError{Stage: "get", Dir: openListDir, File: filename, Err: err}
	}
	if !found {
		// Retry refresh once when the newly uploaded object is not yet visible.
		if retryRefreshErr := u.refreshPlaybackDir(ctx, target, token, openListDir); retryRefreshErr != nil {
			refreshErr = retryRefreshErr
		} else {
			refreshErr = nil
		}
		data, found, err = u.fsGet(ctx, target, token, filePath)
		if err != nil {
			return webURL, "", &PlaybackLinkError{Stage: "get", Dir: openListDir, File: filename, Err: err}
		}
		if !found {
			if refreshErr != nil {
				return webURL, "", &PlaybackLinkError{Stage: "refresh", Dir: openListDir, File: filename, Err: refreshErr}
			}
			return webURL, "", &PlaybackLinkError{Stage: "missing_file", Dir: openListDir, File: filename}
		}
	}
	if strings.TrimSpace(data.Sign) == "" {
		return webURL, "", &PlaybackLinkError{Stage: "missing_sign", Dir: openListDir, File: filename}
	}
	return webURL, openListDirectURL(target, filePath, data.Sign), nil
}

func (u *OpenListUploader) playbackTarget(remoteDest string) (OpenListTargetConfig, bool) {
	u.mu.RLock()
	defer u.mu.RUnlock()
	if len(u.Targets) == 0 {
		return OpenListTargetConfig{}, false
	}
	remoteName := ""
	if idx := strings.IndexByte(remoteDest, ':'); idx > 0 {
		remoteName = strings.ToLower(strings.TrimSpace(remoteDest[:idx]))
	}
	// Prefer a target matching the rclone remote name (e.g. teldrive -> openlist-tgdrive).
	if remoteName == "teldrive" || remoteName == "tgdrive" {
		if t, ok := u.Targets["openlist-tgdrive"]; ok {
			return t, true
		}
	}
	if remoteName != "" {
		for id, t := range u.Targets {
			if strings.Contains(strings.ToLower(id), remoteName) {
				return t, true
			}
		}
		// Never fall back to an unrelated backend (e.g. Google Drive) when an
		// explicit remote name was requested; returning false lets callers fall
		// back to HLSDL_OPENLIST_* environment settings instead of emitting a
		// bogus playback link under the wrong MountPath.
		return OpenListTargetConfig{}, false
	}
	if t, ok := u.Targets["openlist-tgdrive"]; ok {
		return t, true
	}
	ids := make([]string, 0, len(u.Targets))
	for id := range u.Targets {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return u.Targets[ids[0]], true
}

func remoteDestPath(remoteDest string) string {
	remoteDest = strings.TrimSpace(remoteDest)
	if idx := strings.IndexByte(remoteDest, ':'); idx >= 0 {
		return strings.Trim(strings.TrimSpace(remoteDest[idx+1:]), "/")
	}
	return strings.Trim(remoteDest, "/")
}

func sanitizeOpenListMessage(msg string) string {
	msg = strings.TrimSpace(msg)
	if len(msg) > 120 {
		msg = msg[:120] + "..."
	}
	return msg
}

// OpenListReconcileFile pairs a persisted remote path with the retained local
// media file that must prove its content hash.
type OpenListReconcileFile struct {
	RemotePath string
	LocalPath  string
}

// ReconcileOpenListFiles performs read-only, per-file reconciliation of an
// uncertain delivery. It never uploads, overwrites or deletes anything. Every
// file must be proven by a driver-provided full-content hash; any mismatch,
// missing object or missing hash leaves the delivery frozen.
func (u *OpenListUploader) ReconcileOpenListFiles(ctx context.Context, targetID string, files []OpenListReconcileFile) (Result, error) {
	if u == nil {
		return Result{}, errors.New("openlist uploader is not configured")
	}
	target, ok := u.getTarget(strings.TrimSpace(targetID))
	if !ok {
		return Result{}, fmt.Errorf("openlist target %q is not configured", targetID)
	}
	if err := validateOpenListBaseURL(target.BaseURL); err != nil {
		return Result{}, err
	}
	if len(files) == 0 {
		return Result{}, errors.New("no openlist files to reconcile")
	}
	token, cleanup, err := u.resolveToken(ctx, target)
	if cleanup != nil {
		defer cleanup()
	}
	if err != nil {
		return Result{}, err
	}

	remotePaths := make([]string, 0, len(files))
	fileLinks := make([]tasks.OpenListFileLink, 0, len(files))
	for _, pair := range files {
		remotePath := strings.TrimSpace(pair.RemotePath)
		localPath := strings.TrimSpace(pair.LocalPath)
		if remotePath == "" || localPath == "" {
			return Result{}, errors.New("openlist reconciliation requires both remote and local paths")
		}
		info, err := os.Stat(localPath)
		if err != nil {
			return Result{}, fmt.Errorf("stat retained media %s: %w", filepath.Base(localPath), err)
		}
		if !info.Mode().IsRegular() || info.Size() <= 0 {
			return Result{}, fmt.Errorf("invalid retained media %s", filepath.Base(localPath))
		}
		meta, found, err := u.fsGet(ctx, target, token, remotePath)
		if err != nil {
			return Result{}, err
		}
		if !found {
			return Result{}, fmt.Errorf("remote file %s not found", remotePath)
		}
		_, sign, err := verifyPreexistingContent(meta, remotePath, localPath, info.Size())
		if err != nil {
			return Result{}, err
		}
		remotePaths = append(remotePaths, remotePath)
		if strings.TrimSpace(sign) != "" {
			fileLinks = append(fileLinks, tasks.OpenListFileLink{
				RemotePath: remotePath,
				DirectURL:  openListDirectURL(target, remotePath, sign),
			})
		}
	}

	extID := remotePaths[0]
	extURL := target.BaseURL + escapeOpenListPath(remotePaths[0])
	webPath := remotePaths[0]
	if len(remotePaths) > 1 {
		remoteDir := path.Dir(remotePaths[0])
		extID = fmt.Sprintf("%s (%d files)", remoteDir, len(remotePaths))
		extURL = target.BaseURL + escapeOpenListPath(remoteDir)
		webPath = remoteDir
	}
	return Result{
		ExternalID:        extID,
		ExternalURL:       extURL,
		RemotePaths:       remotePaths,
		RemoteState:       "verified:hash",
		OpenListWebURL:    openListWebURL(target, webPath),
		OpenListFiles:     fileLinks,
		ReceiptVerifiedAt: time.Now().UTC(),
	}, nil
}

// ReconcileOpenListRemote reconciles one remote file. It delegates to the
// per-file path so single and multi-file deliveries use the same identity gate.
func (u *OpenListUploader) ReconcileOpenListRemote(ctx context.Context, targetID, remotePath, localPath string) (Result, error) {
	return u.ReconcileOpenListFiles(ctx, targetID, []OpenListReconcileFile{{RemotePath: remotePath, LocalPath: localPath}})
}

var _ Uploader = (*OpenListUploader)(nil)
