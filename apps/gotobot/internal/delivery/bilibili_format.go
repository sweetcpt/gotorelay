package delivery

// Bilibili metadata formatting and upload argument construction.
//
// Attribution:
//   - Title, multiline description, redundant source-URL cleanup, tag limits,
//     and 406/603 diagnostic classification are ported from fqscfqj/Y2A-Auto
//     @ 312fc8db (modules/bilibili_uploader.py, GNU GPL v3; see
//     apps/gotobot/tools/publisher_auth/NOTICE.md).
//   - CLI flag schema and allowed values match biliup/biliup @ 8204f53a
//     (crates/biliup-cli/src/cli.rs, MIT) and biliup-cli 1.2.1+.

import (
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	BilibiliTitleLimit      = 80
	BilibiliDescLimit       = 2000
	BilibiliTagMaxCount     = 12
	BilibiliTagMaxRunes     = 20
	BilibiliMinDelaySeconds = 4 * 3600
	BilibiliMaxDelaySeconds = 15 * 86400
)

var (
	inlineWhitespaceRe = regexp.MustCompile(`[^\S\n]+`)
	biliErrCodeRe      = regexp.MustCompile(`(?:错误代码[:：]\s*|code[=:]\s*)(-?\d+)`)

	allowedBilibiliSubmits = []string{"app", "web", "b-cut-android"}
	allowedBilibiliLines   = []string{
		"bldsa", "cnbldsa", "andsa", "atdsa",
		"bda2", "cnbd", "anbd", "atbd",
		"tx", "cntx", "antx", "attx",
		"bda", "txa", "alia",
	}
)

// ValidBilibiliSubmit reports whether submit is empty or a supported biliup-cli
// --submit target.
func ValidBilibiliSubmit(submit string) bool {
	s := strings.ToLower(strings.TrimSpace(submit))
	return s == "" || slices.Contains(allowedBilibiliSubmits, s)
}

// ValidBilibiliLine reports whether line is empty or a supported biliup-cli
// --line upload CDN line.
func ValidBilibiliLine(line string) bool {
	l := strings.ToLower(strings.TrimSpace(line))
	return l == "" || slices.Contains(allowedBilibiliLines, l)
}

// FormatBilibiliTitle collapses whitespace and enforces Bilibili's 80-rune
// title limit. Empty titles fall back to "自动上传视频".
func FormatBilibiliTitle(raw string) string {
	compact := strings.Join(strings.Fields(strings.TrimSpace(raw)), " ")
	if compact == "" {
		return "自动上传视频"
	}
	if utf8.RuneCountInString(compact) <= BilibiliTitleLimit {
		return compact
	}
	runes := []rune(compact)
	return string(runes[:BilibiliTitleLimit-3]) + "..."
}

// NormalizeMultilineText normalizes line endings, collapses inline spaces, and
// limits blank-line runs without flattening paragraph breaks.
func NormalizeMultilineText(text string) string {
	normalized := strings.ReplaceAll(strings.ReplaceAll(text, "\r\n", "\n"), "\r", "\n")
	lines := make([]string, 0, 16)
	lastBlank := true
	for _, rawLine := range strings.Split(normalized, "\n") {
		line := strings.TrimSpace(inlineWhitespaceRe.ReplaceAllString(rawLine, " "))
		if line == "" {
			if !lastBlank && len(lines) > 0 {
				lines = append(lines, "")
			}
			lastBlank = true
			continue
		}
		lines = append(lines, line)
		lastBlank = false
	}
	for len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	return strings.Join(lines, "\n")
}

// FormatBilibiliDescription removes standalone redundant source URL lines and
// enforces Bilibili's 2000-rune description limit while preserving intentional
// source attributions (e.g. "源视频: https://...").
func FormatBilibiliDescription(desc, sourceURL string) string {
	normalized := NormalizeMultilineText(desc)
	visibleURL := strings.TrimSpace(sourceURL)
	if normalized != "" && visibleURL != "" {
		cleaned := make([]string, 0, 16)
		for _, rawLine := range strings.Split(normalized, "\n") {
			if strings.TrimSpace(rawLine) == visibleURL {
				continue
			}
			cleaned = append(cleaned, rawLine)
		}
		normalized = NormalizeMultilineText(strings.Join(cleaned, "\n"))
	}
	if utf8.RuneCountInString(normalized) <= BilibiliDescLimit {
		return normalized
	}
	runes := []rune(normalized)
	return strings.TrimRight(string(runes[:BilibiliDescLimit-3]), " \n\t") + "..."
}

// FormatBilibiliTags trims, deduplicates, enforces 20 runes per tag, and caps
// tags at Bilibili's 12-tag limit.
func FormatBilibiliTags(tags []string) []string {
	if len(tags) == 0 {
		return nil
	}
	out := make([]string, 0, min(len(tags), BilibiliTagMaxCount))
	for _, raw := range tags {
		tag := strings.TrimSpace(raw)
		if tag == "" {
			continue
		}
		if utf8.RuneCountInString(tag) > BilibiliTagMaxRunes {
			tag = string([]rune(tag)[:BilibiliTagMaxRunes])
		}
		if slices.Contains(out, tag) {
			continue
		}
		out = append(out, tag)
		if len(out) >= BilibiliTagMaxCount {
			break
		}
	}
	return out
}

// BuildBiliupUploadArgs validates upload parameters and returns the exact
// biliup-cli argument slice plus the formatted title used for readback checks.
func BuildBiliupUploadArgs(accountConfig string, defaultTID int, req Request, files []string, now time.Time) ([]string, string, error) {
	submit := strings.ToLower(strings.TrimSpace(req.BilibiliSubmit))
	if !ValidBilibiliSubmit(submit) {
		return nil, "", fmt.Errorf("unsupported biliup submit mode %q", req.BilibiliSubmit)
	}
	line := strings.ToLower(strings.TrimSpace(req.BilibiliLine))
	if !ValidBilibiliLine(line) {
		return nil, "", fmt.Errorf("unsupported biliup upload line %q", req.BilibiliLine)
	}
	if req.Copyright != 0 && req.Copyright != 1 && req.Copyright != 2 {
		return nil, "", fmt.Errorf("invalid Bilibili copyright %d (want 0, 1, or 2)", req.Copyright)
	}
	if req.DelaySeconds != 0 && (req.DelaySeconds < BilibiliMinDelaySeconds || req.DelaySeconds > BilibiliMaxDelaySeconds) {
		return nil, "", fmt.Errorf("biliup dtime delay must be 0 or between %d and %d seconds", BilibiliMinDelaySeconds, BilibiliMaxDelaySeconds)
	}
	if req.UploadLimit < 0 || req.UploadLimit > 10 {
		return nil, "", fmt.Errorf("invalid biliup upload limit %d (want 0..10)", req.UploadLimit)
	}

	title := FormatBilibiliTitle(req.Title)
	desc := FormatBilibiliDescription(req.Description, req.SourceURL)
	tags := FormatBilibiliTags(req.Tags)

	partition := defaultTID
	if partition <= 0 {
		partition = 171
	}
	if req.Partition > 0 {
		partition = req.Partition
	}

	args := []string{
		"--user-cookie", accountConfig,
		"--rust-log", "biliup::uploader::bilibili=info",
		"upload",
		"--yes",
		"--title", title,
		"--desc", desc,
		"--tag", strings.Join(tags, ","),
		"--tid", strconv.Itoa(partition),
	}
	if strings.EqualFold(strings.TrimSpace(req.SourceSite), "showroom") {
		args = append(args, "--extra-fields", `{"watermark":{"state":0}}`)
	}
	if submit != "" {
		args = append(args, "--submit", submit)
	}
	if line != "" {
		args = append(args, "--line", line)
	}
	if req.UploadLimit > 0 {
		args = append(args, "--limit", strconv.Itoa(req.UploadLimit))
	}
	if cover := strings.TrimSpace(req.CoverPath); cover != "" {
		args = append(args, "--cover", cover)
	}
	if dynamic := strings.TrimSpace(req.Dynamic); dynamic != "" {
		args = append(args, "--dynamic", truncateRunes(dynamic, 233))
	}
	if req.DelaySeconds > 0 {
		if now.IsZero() {
			now = time.Now().UTC()
		}
		args = append(args, "--dtime", strconv.FormatInt(now.Unix()+int64(req.DelaySeconds), 10))
	}
	if req.NoReprint {
		args = append(args, "--no-reprint", "1")
	}

	sourceURL := strings.TrimSpace(req.SourceURL)
	copyright := req.Copyright
	if copyright == 0 {
		if sourceURL != "" {
			copyright = 2
		} else {
			copyright = 1
		}
	}
	if copyright == 2 {
		args = append(args, "--copyright", "2")
		if sourceURL != "" {
			args = append(args, "--source", sourceURL)
		}
	} else {
		args = append(args, "--copyright", "1")
	}

	args = append(args, "--")
	args = append(args, files...)
	return args, title, nil
}

// ClassifyBilibiliError maps sanitized failure strings to operator guidance
// derived from Y2A-Auto's Bilibili uploader diagnostics without leaking secrets.
func ClassifyBilibiliError(errText string) (code string, hint string) {
	lower := strings.ToLower(strings.TrimSpace(errText))
	if lower == "" {
		return "", ""
	}
	if m := biliErrCodeRe.FindStringSubmatch(errText); len(m) == 2 {
		code = m[1]
	}
	switch {
	case code == "406" || strings.Contains(lower, "406"):
		return "406", "preupload 返回 406，通常与 Cookie/buvid 或出口环境风控有关；请核对登录态后再重试。"
	case code == "603" || strings.Contains(lower, "603") || strings.Contains(lower, "异常行为"):
		return "603", "触发账号级风控 603：请先在浏览器创作中心确认账号状态并降低投稿频率，切勿盲目连续重试。"
	case code == "-101" || strings.Contains(lower, "token_info") || strings.Contains(lower, "login") || strings.Contains(lower, "未登录"):
		return "LOGIN_INVALID", "需要有效的 biliup 原生登录 JSON（含 token_info）；请重新登录后再处理。"
	case strings.Contains(lower, "uncertain") || strings.Contains(lower, "readback") || strings.Contains(lower, "timeout") || strings.Contains(lower, "stalled"):
		return "UNCERTAIN", "结果不确定：远端可能已创建稿件，请先通过 BV 号或创作中心核对，切勿盲目重传或删除源文件。"
	default:
		return code, ""
	}
}
