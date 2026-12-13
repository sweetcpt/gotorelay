package delivery

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"gotobot/internal/media"
	"gotobot/internal/scheduler"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"gotobot/internal/security/cookiepool"
	"gotobot/internal/scheduler/tasks"
)

const (
	acfunChunkSize        int64 = 4 << 20
	acfunMaxResponseBytes int64 = 1 << 20
	acfunUserAgent              = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/135.0.0.0 Safari/537.36"
)

type acfunEndpoints struct {
	token       string
	fragment    string
	complete    string
	finish      string
	createVideo string
	qiniu       string
	coverURL    string
	createDouga string
}

func defaultAcfunEndpoints() acfunEndpoints {
	return acfunEndpoints{
		token:       "https://member.acfun.cn/video/api/getKSCloudToken",
		fragment:    "https://upload.kuaishouzt.com/api/upload/fragment",
		complete:    "https://upload.kuaishouzt.com/api/upload/complete",
		finish:      "https://member.acfun.cn/video/api/uploadFinish",
		createVideo: "https://member.acfun.cn/video/api/createVideo",
		qiniu:       "https://member.acfun.cn/common/api/getQiniuToken",
		coverURL:    "https://member.acfun.cn/common/api/getUrlAfterUpload",
		createDouga: "https://member.acfun.cn/video/api/createDouga",
	}
}

// NativeAcfunUploader implements the AcFun upload protocol directly in Go.
// The protocol shape and endpoint fields mirror the repository's
// retired AcFun uploader implementation. Main uses the native uploader
// without starting a Python bridge.
type NativeAcfunUploader struct {
	AccountDir  string
	ChannelID   int
	Timeout     time.Duration
	Credentials CredentialResolver
	HTTPClient  *http.Client

	endpoints acfunEndpoints
}

func NewNativeAcfunUploader(accountDir string, channelID int, timeout time.Duration) *NativeAcfunUploader {
	if channelID <= 0 {
		channelID = 110
	}
	return &NativeAcfunUploader{
		AccountDir: accountDir,
		ChannelID:  channelID,
		Timeout:    timeout,
		endpoints:  defaultAcfunEndpoints(),
	}
}

func (u *NativeAcfunUploader) SetCredentialResolver(resolver CredentialResolver) {
	if u != nil {
		u.Credentials = resolver
	}
}

type acfunDefinitiveError struct{ message string }

func (e *acfunDefinitiveError) Error() string { return e.message }

func definitiveAcfunError(format string, args ...any) error {
	return &acfunDefinitiveError{message: fmt.Sprintf(format, args...)}
}

func classifyAcfunUploadError(err error, remoteStarted bool) error {
	if err == nil {
		return nil
	}
	var timeout net.Error
	if errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &timeout) && timeout.Timeout()) {
		return NewUncertainError("AcFun upload request timed out; media retained, no automatic retransmission")
	}
	var definitive *acfunDefinitiveError
	if !remoteStarted || errors.As(err, &definitive) {
		return err
	}
	return NewUncertainError("AcFun upload transport or response became unverified after remote submission started; media retained, no automatic retransmission")
}

func (u *NativeAcfunUploader) Upload(ctx context.Context, request Request) (Result, error) {
	if u == nil {
		return Result{}, errors.New("AcFun uploader is not configured")
	}
	if request.Platform != tasks.PlatformAcfun {
		return Result{}, errors.New("AcFun uploader platform mismatch")
	}
	files, err := ValidateRegularFiles(request.Files)
	if err != nil {
		return Result{}, err
	}
	if len(files) != 1 {
		return Result{}, errors.New("AcFun uploader requires exactly one video file")
	}
	covers, err := ValidateRegularFiles([]string{request.CoverPath})
	if err != nil || len(covers) != 1 {
		return Result{}, errors.New("AcFun uploader requires one regular cover image")
	}
	if _, err := acfunCoverExtension(covers[0]); err != nil {
		return Result{}, err
	}

	release, err := scheduler.Shared.Acquire(ctx, scheduler.TransferWeight)
	if err != nil {
		return Result{}, err
	}
	defer release()
	cookieFile, cleanupCredential, err := resolveCredential(ctx, u.Credentials, u.AccountDir, request.AccountID, ".json")
	if err != nil {
		return Result{}, err
	}
	defer cleanupCredential()
	cookieHeader, err := loadAcfunMemberCookies(cookieFile)
	if err != nil {
		return Result{}, err
	}

	uploadCtx := ctx
	cancel := func() {}
	if u.Timeout > 0 {
		uploadCtx, cancel = context.WithTimeout(ctx, u.Timeout)
	}
	defer cancel()

	title := truncateRunes(strings.TrimSpace(request.Title), 50)
	if title == "" {
		title = "自动上传视频"
	}
	description := truncateRunes(strings.TrimSpace(request.Description), 1000)
	tags := compactAcfunTags(request.Tags)
	channelID := request.Partition
	if channelID <= 0 {
		channelID = u.ChannelID
	}

	videoInfo, err := os.Stat(files[0])
	if err != nil {
		return Result{}, err
	}
	taskID, videoToken, serverPartSize, err := u.getVideoToken(uploadCtx, cookieHeader, filepath.Base(files[0]), videoInfo.Size())
	if err != nil {
		return Result{}, classifyAcfunUploadError(err, false)
	}
	// The native contract is deliberately fixed at 4 MiB. The existing AcFun
	// protocol returns the server part size, so refuse a different value instead
	// of guessing whether a mismatched fragment geometry would be accepted.
	if serverPartSize != acfunChunkSize {
		return Result{}, fmt.Errorf("AcFun server part size %d does not match required 4 MiB chunks", serverPartSize)
	}

	remoteStarted := true
	fragmentCount, err := u.uploadFileFragments(uploadCtx, files[0], videoToken, acfunChunkSize)
	if err != nil {
		return Result{}, classifyAcfunUploadError(err, remoteStarted)
	}
	if err := u.completeFragments(uploadCtx, videoToken, fragmentCount); err != nil {
		return Result{}, classifyAcfunUploadError(err, remoteStarted)
	}
	videoID, err := u.createVideo(uploadCtx, cookieHeader, taskID, filepath.Base(files[0]))
	if err != nil {
		return Result{}, classifyAcfunUploadError(err, remoteStarted)
	}
	if err := u.uploadFinish(uploadCtx, cookieHeader, taskID); err != nil {
		return Result{}, classifyAcfunUploadError(err, remoteStarted)
	}

	coverToken, err := u.getCoverToken(uploadCtx, cookieHeader, covers[0])
	if err != nil {
		return Result{}, classifyAcfunUploadError(err, remoteStarted)
	}
	coverFragments, err := u.uploadFileFragments(uploadCtx, covers[0], coverToken, acfunChunkSize)
	if err != nil {
		return Result{}, classifyAcfunUploadError(err, remoteStarted)
	}
	if err := u.completeFragments(uploadCtx, coverToken, coverFragments); err != nil {
		return Result{}, classifyAcfunUploadError(err, remoteStarted)
	}
	coverURL, err := u.resolveCoverURL(uploadCtx, cookieHeader, coverToken)
	if err != nil {
		return Result{}, classifyAcfunUploadError(err, remoteStarted)
	}

	dougaID, err := u.createDouga(uploadCtx, cookieHeader, acfunDougaRequest{
		Title:       title,
		Description: description,
		Tags:        tags,
		ChannelID:   channelID,
		CoverURL:    coverURL,
		VideoID:     videoID.Raw,
		SourceURL:   strings.TrimSpace(request.SourceURL),
	})
	if err != nil {
		return Result{}, classifyAcfunUploadError(err, remoteStarted)
	}
	return Result{
		ExternalID:        "AC" + dougaID,
		ExternalURL:       "https://www.acfun.cn/v/ac" + dougaID,
		ReceiptVerifiedAt: time.Now().UTC(),
	}, nil
}

func compactAcfunTags(tags []string) []string {
	out := make([]string, 0, 6)
	for _, raw := range tags {
		tag := strings.TrimSpace(raw)
		if tag == "" {
			continue
		}
		out = append(out, tag)
		if len(out) == 6 {
			break
		}
	}
	return out
}

type acfunCookieJSON struct {
	Name   string `json:"name"`
	Value  string `json:"value"`
	Domain string `json:"domain"`
}

func loadAcfunMemberCookies(path string) (string, error) {
	raw, err := media.ReadBoundedFile(path, 1024*1024)
	if err != nil {
		return "", errors.New("AcFun cookie file is unavailable")
	}
	pairs := make([]string, 0)
	trimmed := strings.TrimSpace(string(raw))
	if strings.HasPrefix(trimmed, "[") {
		var cookies []acfunCookieJSON
		if err := json.Unmarshal(raw, &cookies); err != nil {
			return "", errors.New("invalid AcFun cookie JSON")
		}
		for _, cookie := range cookies {
			if !acfunCookieDomainMatches("member.acfun.cn", cookie.Domain) {
				continue
			}
			pair, ok := acfunCookiePair(cookie.Name, cookie.Value)
			if ok {
				pairs = append(pairs, pair)
			}
		}
	} else {
		cookies, err := cookiepool.ParseNetscapeCookieFile(raw)
		if err != nil {
			return "", errors.New("invalid AcFun cookie file")
		}
		for _, cookie := range cookies {
			if !acfunCookieDomainMatches("member.acfun.cn", cookie.Domain) {
				continue
			}
			pair, ok := acfunCookiePair(cookie.Name, cookie.Value)
			if ok {
				pairs = append(pairs, pair)
			}
		}
	}
	if len(pairs) == 0 {
		return "", errors.New("AcFun cookie file has no member.acfun.cn credentials")
	}
	return strings.Join(pairs, "; "), nil
}

func acfunCookieDomainMatches(host, rawDomain string) bool {
	host = strings.ToLower(strings.TrimSpace(host))
	domain := strings.ToLower(strings.TrimPrefix(strings.TrimSpace(rawDomain), "."))
	if domain == "" || (domain != "acfun.cn" && !strings.HasSuffix(domain, ".acfun.cn")) {
		return false
	}
	return host == domain || strings.HasSuffix(host, "."+domain)
}

func acfunCookiePair(name, value string) (string, bool) {
	name = strings.TrimSpace(name)
	value = strings.TrimSpace(value)
	if name == "" || value == "" || strings.ContainsAny(name, "=;\r\n\t ") || strings.ContainsAny(value, ";\r\n") {
		return "", false
	}
	return name + "=" + value, true
}

func (u *NativeAcfunUploader) client() *http.Client {
	base := u.HTTPClient
	if base == nil {
		base = http.DefaultClient
	}
	// The known protocol uses fixed hosts. A redirect can leak credentials or
	// replay a non-idempotent POST; report it as an unverified response instead.
	client := *base
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &client
}

func (u *NativeAcfunUploader) readJSONResponse(resp *http.Response, out any) error {
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, acfunMaxResponseBytes+1))
	if err != nil {
		return err
	}
	if int64(len(body)) > acfunMaxResponseBytes {
		return errors.New("AcFun response exceeded size limit")
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("AcFun HTTP %d", resp.StatusCode)
	}
	if err := json.Unmarshal(body, out); err != nil {
		return errors.New("invalid AcFun JSON response")
	}
	return nil
}

func (u *NativeAcfunUploader) postForm(ctx context.Context, endpoint, cookieHeader string, form url.Values, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json, text/plain, */*")
	req.Header.Set("User-Agent", acfunUserAgent)
	req.Header.Set("Origin", "https://member.acfun.cn")
	req.Header.Set("Referer", "https://member.acfun.cn/upload-video")
	if cookieHeader != "" {
		req.Header.Set("Cookie", cookieHeader)
	}
	resp, err := u.client().Do(req)
	if err != nil {
		return err
	}
	return u.readJSONResponse(resp, out)
}

func (u *NativeAcfunUploader) getVideoToken(ctx context.Context, cookieHeader, filename string, size int64) (string, string, int64, error) {
	var response struct {
		TaskID       json.RawMessage `json:"taskId"`
		Token        string          `json:"token"`
		UploadConfig struct {
			PartSize int64 `json:"partSize"`
		} `json:"uploadConfig"`
	}
	if err := u.postForm(ctx, u.endpoints.token, cookieHeader, url.Values{
		"fileName": {filename},
		"size":     {strconv.FormatInt(size, 10)},
		"template": {"1"},
	}, &response); err != nil {
		return "", "", 0, err
	}
	taskID, err := acfunScalar(response.TaskID)
	if err != nil || taskID == "" || strings.TrimSpace(response.Token) == "" || response.UploadConfig.PartSize <= 0 {
		return "", "", 0, definitiveAcfunError("AcFun upload token response is missing required fields")
	}
	return taskID, strings.TrimSpace(response.Token), response.UploadConfig.PartSize, nil
}

func (u *NativeAcfunUploader) uploadFileFragments(ctx context.Context, path, token string, chunkSize int64) (int, error) {
	file, err := os.Open(path)
	if err != nil {
		return 0, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return 0, err
	}
	if !info.Mode().IsRegular() || info.Size() <= 0 {
		return 0, definitiveAcfunError("AcFun upload source is empty or not regular")
	}
	count := int((info.Size() + chunkSize - 1) / chunkSize)
	for fragmentID := 0; fragmentID < count; fragmentID++ {
		offset := int64(fragmentID) * chunkSize
		length := min(chunkSize, info.Size()-offset)
		reader := io.NewSectionReader(file, offset, length)
		if err := u.uploadFragment(ctx, token, fragmentID, reader, length); err != nil {
			return fragmentID, err
		}
	}
	return count, nil
}

func (u *NativeAcfunUploader) uploadFragment(ctx context.Context, token string, fragmentID int, body io.Reader, size int64) error {
	target, err := url.Parse(u.endpoints.fragment)
	if err != nil {
		return err
	}
	query := target.Query()
	query.Set("fragment_id", strconv.Itoa(fragmentID))
	query.Set("upload_token", token)
	target.RawQuery = query.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target.String(), body)
	if err != nil {
		return err
	}
	req.ContentLength = size
	req.Header.Set("Content-Type", "application/octet-stream")
	req.Header.Set("Accept", "*/*")
	req.Header.Set("User-Agent", acfunUserAgent)
	resp, err := u.client().Do(req)
	if err != nil {
		return err
	}
	var response struct {
		Result int `json:"result"`
	}
	if err := u.readJSONResponse(resp, &response); err != nil {
		return err
	}
	if response.Result != 1 {
		return definitiveAcfunError("AcFun fragment %d was rejected", fragmentID)
	}
	return nil
}

func (u *NativeAcfunUploader) completeFragments(ctx context.Context, token string, count int) error {
	target, err := url.Parse(u.endpoints.complete)
	if err != nil {
		return err
	}
	query := target.Query()
	query.Set("fragment_count", strconv.Itoa(count))
	query.Set("upload_token", token)
	target.RawQuery = query.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target.String(), nil)
	if err != nil {
		return err
	}
	req.ContentLength = 0
	req.Header.Set("Accept", "*/*")
	req.Header.Set("User-Agent", acfunUserAgent)
	resp, err := u.client().Do(req)
	if err != nil {
		return err
	}
	var response struct {
		Result int `json:"result"`
	}
	if err := u.readJSONResponse(resp, &response); err != nil {
		return err
	}
	if response.Result != 1 {
		return definitiveAcfunError("AcFun fragment completion was rejected")
	}
	return nil
}

type acfunScalarValue struct {
	Text string
	Raw  json.RawMessage
}

func (u *NativeAcfunUploader) createVideo(ctx context.Context, cookieHeader, taskID, filename string) (acfunScalarValue, error) {
	var response struct {
		Result  int             `json:"result"`
		VideoID json.RawMessage `json:"videoId"`
	}
	if err := u.postForm(ctx, u.endpoints.createVideo, cookieHeader, url.Values{
		"videoKey": {taskID},
		"fileName": {filename},
		"vodType":  {"ksCloud"},
	}, &response); err != nil {
		return acfunScalarValue{}, err
	}
	if response.Result != 0 {
		return acfunScalarValue{}, definitiveAcfunError("AcFun createVideo was rejected with code %d", response.Result)
	}
	videoID, err := parseAcfunScalarValue(response.VideoID)
	if err != nil || videoID.Text == "" {
		return acfunScalarValue{}, errors.New("AcFun createVideo returned no videoId")
	}
	return videoID, nil
}

func (u *NativeAcfunUploader) uploadFinish(ctx context.Context, cookieHeader, taskID string) error {
	var response struct {
		Result int `json:"result"`
	}
	if err := u.postForm(ctx, u.endpoints.finish, cookieHeader, url.Values{"taskId": {taskID}}, &response); err != nil {
		return err
	}
	// The retained protocol implementation logs a non-zero uploadFinish result
	// and continues to createDouga. Keep that observed behavior; transport or
	// malformed responses still stop as uncertain via the caller.
	return nil
}

func (u *NativeAcfunUploader) getCoverToken(ctx context.Context, cookieHeader, coverPath string) (string, error) {
	ext, err := acfunCoverExtension(coverPath)
	if err != nil {
		return "", err
	}
	random := make([]byte, 8)
	if _, err := rand.Read(random); err != nil {
		return "", err
	}
	filename := "cover-" + hex.EncodeToString(random) + ext
	var response struct {
		Info struct {
			Token string `json:"token"`
		} `json:"info"`
	}
	if err := u.postForm(ctx, u.endpoints.qiniu, cookieHeader, url.Values{"fileName": {filename}}, &response); err != nil {
		return "", err
	}
	if strings.TrimSpace(response.Info.Token) == "" {
		return "", definitiveAcfunError("AcFun cover token response is missing token")
	}
	return strings.TrimSpace(response.Info.Token), nil
}

func acfunCoverExtension(path string) (string, error) {
	ext := strings.ToLower(filepath.Ext(path))
	if ext == ".jpeg" {
		ext = ".jpg"
	}
	switch ext {
	case ".jpg", ".png", ".webp":
		return ext, nil
	default:
		return "", definitiveAcfunError("AcFun cover format %q is unsupported", ext)
	}
}

func (u *NativeAcfunUploader) resolveCoverURL(ctx context.Context, cookieHeader, token string) (string, error) {
	var response struct {
		URL string `json:"url"`
	}
	if err := u.postForm(ctx, u.endpoints.coverURL, cookieHeader, url.Values{
		"bizFlag": {"web-douga-cover"},
		"token":   {token},
	}, &response); err != nil {
		return "", err
	}
	if strings.TrimSpace(response.URL) == "" {
		return "", definitiveAcfunError("AcFun cover URL response is missing url")
	}
	return strings.TrimSpace(response.URL), nil
}

type acfunDougaRequest struct {
	Title       string
	Description string
	Tags        []string
	ChannelID   int
	CoverURL    string
	VideoID     json.RawMessage
	SourceURL   string
}

func (u *NativeAcfunUploader) createDouga(ctx context.Context, cookieHeader string, input acfunDougaRequest) (string, error) {
	tagsJSON, err := json.Marshal(input.Tags)
	if err != nil {
		return "", err
	}
	videoJSON, err := json.Marshal([]struct {
		VideoID json.RawMessage `json:"videoId"`
		Title   string          `json:"title"`
	}{{VideoID: input.VideoID, Title: input.Title}})
	if err != nil {
		return "", err
	}
	creationType := "3"
	form := url.Values{
		"title":           {input.Title},
		"description":     {input.Description},
		"tagNames":        {string(tagsJSON)},
		"creationType":    {creationType},
		"channelId":       {strconv.Itoa(input.ChannelID)},
		"coverUrl":        {input.CoverURL},
		"videoInfos":      {string(videoJSON)},
		"isJoinUpCollege": {"0"},
		"isSyncKs":        {"0"},
		"originalDeclare": {"1"},
	}
	if strings.TrimSpace(input.SourceURL) != "" {
		form.Set("creationType", "1")
		form.Set("originalLinkUrl", strings.TrimSpace(input.SourceURL))
		form.Set("originalDeclare", "0")
	}
	var response struct {
		Result  int             `json:"result"`
		DougaID json.RawMessage `json:"dougaId"`
	}
	if err := u.postForm(ctx, u.endpoints.createDouga, cookieHeader, form, &response); err != nil {
		return "", err
	}
	if response.Result != 0 {
		return "", definitiveAcfunError("AcFun createDouga was rejected with code %d", response.Result)
	}
	dougaID, err := acfunScalar(response.DougaID)
	if err != nil || dougaID == "" {
		return "", errors.New("AcFun createDouga returned no dougaId")
	}
	if _, err := strconv.ParseUint(dougaID, 10, 64); err != nil {
		return "", errors.New("AcFun createDouga returned invalid dougaId")
	}
	return dougaID, nil
}

func acfunScalar(raw json.RawMessage) (string, error) {
	value, err := parseAcfunScalarValue(raw)
	return value.Text, err
}

func parseAcfunScalarValue(raw json.RawMessage) (acfunScalarValue, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return acfunScalarValue{}, errors.New("missing scalar")
	}
	var text string
	if err := json.Unmarshal(raw, &text); err == nil {
		text = strings.TrimSpace(text)
		if text == "" {
			return acfunScalarValue{}, errors.New("empty scalar")
		}
		return acfunScalarValue{Text: text, Raw: append(json.RawMessage(nil), raw...)}, nil
	}
	var number json.Number
	if err := json.Unmarshal(raw, &number); err == nil {
		return acfunScalarValue{Text: number.String(), Raw: append(json.RawMessage(nil), raw...)}, nil
	}
	return acfunScalarValue{}, errors.New("invalid scalar")
}

var _ Uploader = (*NativeAcfunUploader)(nil)
