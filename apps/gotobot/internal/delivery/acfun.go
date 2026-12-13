package delivery

import (
	"context"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
)

var acPattern = regexp.MustCompile(`\bAC([0-9]+)\b`)

type AcfunUploader struct {
	PythonPath     string
	ScriptPath     string
	AccountDir     string
	ChannelID      int
	CommandTimeout time.Duration
	Credentials    CredentialResolver
}

func NewAcfunUploader(pythonPath, scriptPath, accountDir string, channelID int) *AcfunUploader {
	return NewAcfunUploaderWithTimeout(pythonPath, scriptPath, accountDir, channelID, 0)
}

func NewAcfunUploaderWithTimeout(pythonPath, scriptPath, accountDir string, channelID int, timeout time.Duration) *AcfunUploader {
	if channelID <= 0 {
		channelID = 110
	}
	return &AcfunUploader{PythonPath: pythonPath, ScriptPath: scriptPath, AccountDir: accountDir, ChannelID: channelID, CommandTimeout: timeout}
}

func (u *AcfunUploader) SetCredentialResolver(resolver CredentialResolver) {
	if u != nil {
		u.Credentials = resolver
	}
}

func (u *AcfunUploader) Upload(ctx context.Context, request Request) (Result, error) {
	files, err := ValidateRegularFiles(request.Files)
	if err != nil {
		return Result{}, err
	}
	cookieFile, cleanupCredential, err := resolveCredential(ctx, u.Credentials, u.AccountDir, request.AccountID, ".json")
	if err != nil {
		return Result{}, err
	}
	defer cleanupCredential()
	if len(files) != 1 {
		return Result{}, fmt.Errorf("AcFun uploader requires exactly one video file")
	}
	title := truncateRunes(strings.TrimSpace(request.Title), 50)
	if title == "" {
		title = "自动上传视频"
	}
	args := []string{u.ScriptPath, "--cookie", cookieFile, "--video", files[0], "--title", title, "--desc", truncateRunes(request.Description, 1000), "--tags", strings.Join(request.Tags, ","), "--channel", strconv.Itoa(u.ChannelID)}
	if strings.TrimSpace(request.SourceURL) != "" {
		args = append(args, "--original", request.SourceURL)
	}

	// Policy: the AcFun helper script offers no reliable, stage-annotated
	// progress callback, so its output can neither extend a stall timer nor
	// prove the publish step. Any command failure — stall, timeout or
	// abnormal exit — ends as an uncertain outcome: media retained, no
	// automatic retransmission. The operator-configured CommandTimeout
	// remains the only time bound.
	commandCtx, cancel := commandContext(ctx, u.CommandTimeout)
	defer cancel()
	output, err := runCommand(commandCtx, u.PythonPath, args...)
	if err != nil {
		return Result{}, UncertainCommandOutcome("acfun", "command failed")
	}
	result := Result{}
	if match := acPattern.FindStringSubmatch(output); len(match) == 2 {
		result.ExternalID = "AC" + match[1]
		result.ExternalURL = "https://www.acfun.cn/v/ac" + match[1]
	}
	return result, nil
}
