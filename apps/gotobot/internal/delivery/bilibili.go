package delivery

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"gotobot/internal/media"
	"gotobot/internal/media/processrun"
	"gotobot/internal/scheduler/tasks"
)

var (
	biliLogColor = regexp.MustCompile(`\x1b\[[0-9;]*m`)
	// The Python distribution prints the uploader's source location instead of its Rust log target.
	biliSubmitLog = regexp.MustCompile(`(?m)(?:biliup::uploader::bilibili:[^\r\n]*?|^\d{4}-\d{2}-\d{2} \d{2}:\d{2}:\d{2}[ \t]+INFO[ \t]+ThreadId\(\d+\)[ \t]+crates/biliup/src/uploader/bilibili\.rs:\d+:[ \t]+)ResponseData \{ code: 0, data: Some\(Object \{[^\r\n]*?"bvid": String\("(BV[0-9A-Za-z]{10})"\)`)
)

type BiliupUploader struct {
	Path           string
	AccountDir     string
	DefaultTID     int
	CommandTimeout time.Duration
	Credentials    CredentialResolver
	// Serialize the platform's upload requests and preserve a cooldown across
	// process restarts. Account aliases must not bypass this protection.
	CooldownStatePath string
	uploadMu          sync.Mutex
	cooldown          biliCooldownState
	// Tests replace only the subprocess boundary; production uses the real CLI.
	runUpload        func(context.Context, string, ...string) (string, error)
	runShow          func(context.Context, string, ...string) (string, error)
	now              func() time.Time
	CollectionClient *BilibiliCollectionClient
	SeasonAdder      func(ctx context.Context, accountConfig, externalID, seasonID string) (string, error)
}

func NewBiliupUploader(path, accountDir string, defaultTID int) *BiliupUploader {
	return NewBiliupUploaderWithTimeout(path, accountDir, defaultTID, 0)
}

func NewBiliupUploaderWithTimeout(path, accountDir string, defaultTID int, timeout time.Duration) *BiliupUploader {
	if defaultTID <= 0 {
		defaultTID = 171
	}
	return &BiliupUploader{Path: path, AccountDir: accountDir, DefaultTID: defaultTID, CommandTimeout: timeout}
}

func (u *BiliupUploader) SetCredentialResolver(resolver CredentialResolver) {
	if u != nil {
		u.Credentials = resolver
	}
}

func truncateRunes(value string, limit int) string {
	if limit <= 0 || utf8.RuneCountInString(value) <= limit {
		return value
	}
	return string([]rune(value)[:limit])
}

func (u *BiliupUploader) Upload(ctx context.Context, request Request) (Result, error) {
	u.uploadMu.Lock()
	defer u.uploadMu.Unlock()
	if err := ctx.Err(); err != nil {
		return Result{}, err
	}
	nowFn := u.now
	if nowFn == nil {
		nowFn = time.Now
	}
	if err := u.loadCooldown(); err != nil {
		return Result{}, err
	}
	if until := u.cooldownUntil(); until.After(nowFn()) {
		return Result{}, &BilibiliCooldownError{Until: until}
	}
	files, err := ValidateRegularFiles(request.Files)
	if err != nil {
		return Result{}, err
	}
	accountConfig, cleanupCredential, err := resolveCredential(ctx, u.Credentials, u.AccountDir, request.AccountID, ".json")
	if err != nil {
		return Result{}, err
	}
	defer cleanupCredential()
	// Upstream --config selects the glob-based config uploader, not the
	// explicit-file command. Use the exact same login file for upload and show.
	if err := validateBiliupLoginFile(accountConfig); err != nil {
		return Result{}, err
	}
	if strings.TrimSpace(request.CoverPath) != "" {
		covers, coverErr := ValidateRegularFiles([]string{request.CoverPath})
		if coverErr != nil {
			return Result{}, coverErr
		}
		request.CoverPath = covers[0]
	}
	args, title, err := BuildBiliupUploadArgs(accountConfig, u.DefaultTID, request, files, nowFn().UTC())
	if err != nil {
		return Result{}, err
	}

	// Policy: the biliup CLI offers no reliable, stage-annotated progress
	// callback, so its output can neither extend a stall timer nor prove the
	// publish step. Any command failure — stall, timeout or abnormal exit —
	// therefore ends as an uncertain outcome: media retained, no automatic
	// retransmission. The operator-configured CommandTimeout remains the only
	// time bound.
	commandCtx, cancel := commandContext(ctx, u.CommandTimeout)
	defer cancel()
	runUpload := u.runUpload
	if runUpload == nil {
		runUpload = runBiliupUpload
	}
	output, err := runUpload(commandCtx, u.Path, args...)
	if err != nil {
		if errors.Is(err, errBiliPreuploadLimit) {
			until, saveErr := u.startCooldown(nowFn())
			if len(files) == 1 && saveErr == nil {
				return Result{}, &BilibiliCooldownError{Until: until}
			}
			return Result{}, UncertainCommandOutcome("biliup", "rate limit with unverified submission or cooldown state")
		}
		return Result{}, UncertainCommandOutcome("biliup", "command failed")
	}
	bv, err := parseBiliupSubmit(output)
	if err != nil {
		return Result{}, UncertainCommandOutcome("biliup", "missing or ambiguous submission receipt")
	}
	result := Result{ExternalID: bv, ExternalURL: "https://www.bilibili.com/video/" + bv}
	// A lost readback is not permission to retry a submission. Keep the BV
	// candidate for reconciliation, and never release the source on this path.
	verifyCtx, verifyCancel := context.WithTimeout(ctx, 90*time.Second)
	defer verifyCancel()
	runShow := u.runShow
	if runShow == nil {
		runShow = runBiliupShow
	}
	raw, err := runShow(verifyCtx, u.Path, "--user-cookie", accountConfig, "--rust-log", "error", "show", bv)
	if err != nil {
		return result, UncertainCommandOutcome("biliup", "submission returned BV but archive readback failed")
	}
	state, err := verifyBiliupArchive(raw, bv, title, len(files))
	if err != nil {
		return result, UncertainCommandOutcome("biliup", "submission archive readback did not match")
	}
	result.RemoteState = strconv.Itoa(state)
	result.ReceiptVerifiedAt = time.Now().UTC()
	if u.cooldown.Level != 0 {
		u.cooldown = biliCooldownState{}
		// A failed reset cannot authorize another upload: the persisted deadline
		// has already expired, and a future read retains the safer old level.
		_ = u.saveCooldown()
	}
	if seasonID := strings.TrimSpace(request.SeasonID); seasonID != "" && result.ExternalID != "" {
		colRes := u.AddToSeasonWithConfig(ctx, accountConfig, result.ExternalID, seasonID)
		result.CollectionStatus = colRes.Status
		result.CollectionError = colRes.Error
	}
	return result, nil
}

// AddToSeason adds an already-uploaded submission (by externalID) to seasonID
// for accountID without re-uploading any media.
func (u *BiliupUploader) AddToSeason(ctx context.Context, accountID, externalID, seasonID string) CollectionResult {
	accountConfig, cleanupCredential, err := resolveCredential(ctx, u.Credentials, u.AccountDir, accountID, ".json")
	if err != nil {
		return CollectionResult{Status: "RETRY", Error: err.Error()}
	}
	defer cleanupCredential()
	if err := validateBiliupLoginFile(accountConfig); err != nil {
		return CollectionResult{Status: "LOGIN_INVALID", Error: err.Error()}
	}
	return u.AddToSeasonWithConfig(ctx, accountConfig, externalID, seasonID)
}

func (u *BiliupUploader) AddToSeasonWithConfig(ctx context.Context, accountConfig, externalID, seasonID string) CollectionResult {
	if u != nil && u.SeasonAdder != nil {
		status, err := u.SeasonAdder(ctx, accountConfig, externalID, seasonID)
		if err != nil {
			return CollectionResult{Status: "RETRY", Error: err.Error()}
		}
		if strings.TrimSpace(status) == "" {
			status = "ADDED"
		}
		return CollectionResult{Status: status}
	}
	client := (*BilibiliCollectionClient)(nil)
	if u != nil {
		client = u.CollectionClient
	}
	if client == nil {
		client = NewBilibiliCollectionClient(nil)
	}
	return client.AddToSeason(ctx, accountConfig, externalID, seasonID)
}

func validateBiliupLoginFile(path string) error {
	raw, err := media.ReadBoundedFile(path, 1024*1024)
	if err != nil {
		return errors.New("biliup login JSON unavailable")
	}
	var login struct {
		TokenInfo struct {
			AccessToken string `json:"access_token"`
		} `json:"token_info"`
	}
	if json.Unmarshal(raw, &login) == nil && strings.TrimSpace(login.TokenInfo.AccessToken) != "" {
		return nil // compatibility with older biliup login files
	}

	// Current biliup accepts Netscape cookies and JSON cookie lists. Preserve
	// these existing files byte-for-byte instead of forcing a second login.
	var list []struct {
		Name  string `json:"name"`
		Value string `json:"value"`
	}
	cookies := make(map[string]string)
	if json.Unmarshal(raw, &list) == nil && list != nil {
		for _, cookie := range list {
			if cookie.Name != "" && cookie.Value != "" {
				cookies[cookie.Name] = cookie.Value
			}
		}
	} else {
		for _, line := range strings.Split(string(raw), "\n") {
			parts := strings.Split(strings.TrimSpace(line), "\t")
			if len(parts) >= 7 && parts[5] != "" && parts[6] != "" {
				cookies[parts[5]] = parts[6]
			}
		}
	}
	for _, required := range []string{"SESSDATA", "bili_jct", "DedeUserID"} {
		if strings.TrimSpace(cookies[required]) == "" {
			return errors.New("biliup cookie file is missing required authentication fields")
		}
	}
	return nil
}

func parseBiliupSubmit(output string) (string, error) {
	output = biliLogColor.ReplaceAllString(output, "")
	ids := map[string]bool{}
	// Rust biliup logs its actual ResponseData after submit; a BV in a title,
	// source URL, progress line, or error is NOT a receipt.
	for _, match := range biliSubmitLog.FindAllStringSubmatch(output, -1) {
		ids[match[1]] = true
	}
	for _, line := range strings.Split(output, "\n") {
		var envelope struct {
			Code *int `json:"code"`
			Data struct {
				BVID string `json:"bvid"`
			} `json:"data"`
		}
		if json.Unmarshal([]byte(strings.TrimSpace(line)), &envelope) == nil &&
			envelope.Code != nil && *envelope.Code == 0 && tasks.ValidBVID(envelope.Data.BVID) {
			ids[envelope.Data.BVID] = true
		}
	}
	if len(ids) == 1 {
		for id := range ids {
			return id, nil
		}
	}
	return "", errors.New("missing or ambiguous Bilibili submission receipt")
}

func runBiliupUpload(ctx context.Context, path string, args ...string) (string, error) {
	result, err := processrun.RunWithOptions(ctx, processrun.Options{
		Env:            append(os.Environ(), "RUST_LOG=biliup::uploader::bilibili=info"),
		CombinedOutput: true, MaxCombinedBytes: maxCommandOutput, ResourceWeight: 50,
	}, path, args...)
	if err != nil {
		var procErr *processrun.Error
		if errors.As(err, &procErr) && procErr.Kind == processrun.ErrorExit && provenBiliPreuploadLimit(result.Combined) {
			return "", errBiliPreuploadLimit
		}
		return "", errors.New("delivery command failed")
	}
	return strings.TrimSpace(result.Combined), nil
}

func runBiliupShow(ctx context.Context, path string, args ...string) (string, error) {
	result, err := processrun.RunWithOptions(ctx, processrun.Options{
		// The Python distribution reads RUST_LOG instead of the CLI log filter.
		Env:            append(os.Environ(), "RUST_LOG=error"),
		MaxStdoutBytes: 1024 * 1024, MaxStderrBytes: 4096,
	}, path, args...)
	if err != nil {
		return "", errors.New("biliup archive lookup failed")
	}
	return result.Stdout, nil
}

func verifyBiliupArchive(raw, bv, title string, parts int) (int, error) {
	// Upstream show prints the authenticated member archive data, not the
	// public video endpoint (which returns 404 while a submission is reviewed).
	var response struct {
		Archive struct {
			BVID  string `json:"bvid"`
			Title string `json:"title"`
			State *int   `json:"state"`
		} `json:"archive"`
		Videos []json.RawMessage `json:"videos"`
	}
	if json.Unmarshal([]byte(raw), &response) != nil ||
		!tasks.ValidBVID(bv) || response.Archive.BVID != bv ||
		response.Archive.Title != title || response.Archive.State == nil ||
		parts <= 0 || len(response.Videos) != parts {
		return 0, errors.New("Bilibili archive identity or parts do not match")
	}
	state := *response.Archive.State
	if !tasks.AcceptedBilibiliArchiveState(strconv.Itoa(state)) {
		return 0, errors.New("Bilibili archive not in an accepted submission state")
	}
	return state, nil
}
