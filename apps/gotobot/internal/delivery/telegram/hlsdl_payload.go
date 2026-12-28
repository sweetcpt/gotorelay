package telegram

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"gotobot/internal/delivery"
	"gotobot/internal/delivery/notifyfmt"
	"gotobot/internal/media/processrun"
	"gotobot/internal/scheduler/tasks"
)

const (
	hlsdlTGPrefix           = "hlsdl-tg://v1?"
	defaultRcloneDest       = "teldrive:/NSFW/autovideo"
	defaultHLSDLMinFreeGiB  = int64(6) // 单条 3.25 GiB 1080p 合并峰值约 ~6.5 GiB，默认留 6 GiB 准入线
	hlsdlCommandTimeout     = 2 * time.Hour
	hlsdlNotifyTimeout      = 15 * time.Second
	hlsdlProgressInterval   = 6 * time.Second
	hlsdlMaxTitleBytes      = 180 // ext4 单文件名上限 255 字节，预留 _1080p.mp4.part 等后缀余量
	hlsdlTempPrefix         = "gotobot-hlsdl-"
	defaultOpenListPort     = "5244"
	hlsdlOpenListReqTimeout = 8 * time.Second
	hlsdlRemuxFreeMargin    = int64(64 << 20) // 重封装临时副本所需空间余量
)

func defaultOpenListAPIBase() string {
	return (&url.URL{
		Scheme: "http",
		Host:   net.JoinHostPort("127.0.0.1", defaultOpenListPort),
	}).String()
}

// HLSDLParsedPayload represents a parsed hlsdl-tg://v1 payload pasted into Telegram.
type HLSDLParsedPayload struct {
	URL             string
	Referer         string
	Origin          string
	SiteBucket      string
	Title           string
	Quality         string
	UA              string
	Engine          string
	RequestedEngine string
}

type hlsdlJob struct {
	ID         string
	Title      string
	URL        string
	Dest       string
	Stage      string
	Progress   string
	QueuedAt   time.Time
	StartedAt  time.Time
	CancelFunc context.CancelFunc
	Canceled   bool
}

type hlsdlManager struct {
	mu           sync.Mutex
	sem          chan struct{}
	activeURLs   map[string]string // mediaURL -> taskID
	jobs         map[string]*hlsdlJob
	order        []string
	destOverride string
}

func newHLSDLManager() *hlsdlManager {
	return &hlsdlManager{
		sem:        make(chan struct{}, 1),
		activeURLs: make(map[string]string),
		jobs:       make(map[string]*hlsdlJob),
	}
}

var (
	unsafeFilenameChars = regexp.MustCompile(`[\\/:*?"<>|\x00-\x1f]+`)
	ytdlpProgressRe     = regexp.MustCompile(`\[download\]\s+(\d+(?:\.\d+)?%)(?:\s+of\s+~?\s*([^\s]+))?(?:\s+at\s+([^\s]+))?(?:\s+ETA\s+([^\s]+))?`)
	ffmpegProgressRe    = regexp.MustCompile(`size=\s*(\d+(?:\.\d+)?\s*[KMGTP]?i?B).*?time=(\d{2}:\d{2}:\d{2}(?:\.\d+)?)(?:.*?speed=\s*([^\s]+))?`)
	rcloneProgressRe    = regexp.MustCompile(`(\d+(?:\.\d+)?\s*[KMGTPE]?i?B\s*/\s*\d+(?:\.\d+)?\s*[KMGTPE]?i?B,\s*\d+%,\s*[^,\n]+,\s*ETA\s+[^\s,\n]+)`)
	rcloneRemoteRe      = regexp.MustCompile(`^[A-Za-z0-9_.-]+:[^\s]*$`)
)

func (h *Handler) hlsdlMgr() *hlsdlManager {
	h.hlsdlOnce.Do(func() {
		if h.hlsdl == nil {
			h.hlsdl = newHLSDLManager()
		}
	})
	return h.hlsdl
}

// CleanupStaleHLSDLTempDirs removes leftover gotobot-hlsdl-* temp directories
// from previous interrupted runs at process startup.
func CleanupStaleHLSDLTempDirs() {
	tmpRoot := strings.TrimSpace(os.Getenv("HLSDL_TMP_DIR"))
	if tmpRoot == "" {
		tmpRoot = os.TempDir()
	}
	removed, err := cleanupStaleHLSDLTempDirsIn(tmpRoot)
	if err != nil {
		log.Printf("[hlsdl] 启动清理临时目录失败 (%s): %v", tmpRoot, err)
		return
	}
	if removed > 0 {
		log.Printf("[hlsdl] 启动自愈：已清理 %d 个遗留临时目录 (%s)", removed, tmpRoot)
	}
}

func cleanupStaleHLSDLTempDirsIn(root string) (int, error) {
	entries, err := os.ReadDir(root)
	if err != nil {
		return 0, err
	}
	removed := 0
	for _, entry := range entries {
		if !entry.IsDir() || !strings.HasPrefix(entry.Name(), hlsdlTempPrefix) {
			continue
		}
		target := filepath.Join(root, entry.Name())
		if err := os.RemoveAll(target); err != nil {
			log.Printf("[hlsdl] 清理遗留目录 %s 失败: %v", target, err)
			continue
		}
		removed++
	}
	return removed, nil
}

func isHLSDLPastedPayload(text string) bool {
	return strings.HasPrefix(strings.TrimSpace(text), hlsdlTGPrefix)
}

func isForbiddenHLSDLIP(ip net.IP) bool {
	if ip == nil {
		return true
	}
	return ip.IsLoopback() ||
		ip.IsPrivate() ||
		ip.IsLinkLocalUnicast() ||
		ip.IsLinkLocalMulticast() ||
		ip.IsMulticast() ||
		ip.IsUnspecified()
}

func validateHLSDLHost(host string) error {
	h := strings.ToLower(strings.TrimSpace(host))
	h = strings.TrimSuffix(h, ".")
	if h == "" {
		return errors.New("目标域名为空")
	}
	if h == "localhost" || strings.HasSuffix(h, ".localhost") ||
		strings.HasSuffix(h, ".local") || strings.HasSuffix(h, ".internal") ||
		h == "metadata.google.internal" {
		return errors.New("禁止访问本机或内网域名")
	}
	if ip := net.ParseIP(h); ip != nil && isForbiddenHLSDLIP(ip) {
		return errors.New("禁止访问回环、私有或保留 IP 地址")
	}
	return nil
}

func validateHLSDLResolvedIPs(ctx context.Context, rawURL string) error {
	u, err := url.Parse(rawURL)
	if err != nil {
		return err
	}
	host := u.Hostname()
	if err := validateHLSDLHost(host); err != nil {
		return err
	}
	if net.ParseIP(host) != nil {
		return nil
	}
	lookupCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	ips, err := net.DefaultResolver.LookupIPAddr(lookupCtx, host)
	if err != nil {
		// DNS 暂不可用时交给 yt-dlp 报出具体网络错误，不掩盖真实原因。
		return nil
	}
	for _, ipAddr := range ips {
		if isForbiddenHLSDLIP(ipAddr.IP) {
			return fmt.Errorf("目标域名解析到受限内网地址 (%s)，已拦截", ipAddr.IP.String())
		}
	}
	return nil
}

func parseHLSDLPayload(raw string) (HLSDLParsedPayload, error) {
	trimmed := strings.TrimSpace(raw)
	if !strings.HasPrefix(trimmed, hlsdlTGPrefix) {
		return HLSDLParsedPayload{}, errors.New("not an hlsdl-tg://v1 payload")
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return HLSDLParsedPayload{}, fmt.Errorf("解析载荷失败: %w", err)
	}
	q := u.Query()
	mediaRaw := strings.TrimSpace(q.Get("url"))
	mediaURL, err := url.Parse(mediaRaw)
	if err != nil || (mediaURL.Scheme != "http" && mediaURL.Scheme != "https") || mediaURL.User != nil || mediaURL.Host == "" {
		return HLSDLParsedPayload{}, errors.New("媒体链接仅支持无凭据的 http/https 地址")
	}
	if err := validateHLSDLHost(mediaURL.Hostname()); err != nil {
		return HLSDLParsedPayload{}, err
	}
	requestedEngine := strings.TrimSpace(q.Get("engine"))
	// 阶段 1 固定走 yt-dlp；后续接入其他引擎时再放开分支。
	engine := "yt-dlp"
	referer := sanitizeHLSDLReferer(q.Get("referer"))
	title := strings.TrimSpace(q.Get("title"))
	if title == "" {
		title = "video"
	}
	quality := strings.TrimSpace(q.Get("quality"))
	return HLSDLParsedPayload{
		URL:             mediaURL.String(),
		Referer:         referer,
		Origin:          originFromReferer(referer),
		SiteBucket:      detectHLSDLSiteBucket(referer, mediaURL.Hostname()),
		Title:           sanitizeHLSDLTitle(title, quality),
		Quality:         quality,
		UA:              strings.TrimSpace(q.Get("ua")),
		Engine:          engine,
		RequestedEngine: requestedEngine,
	}, nil
}

func sanitizeHLSDLReferer(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	u, err := url.Parse(trimmed)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil || u.Host == "" {
		return ""
	}
	if err := validateHLSDLHost(u.Hostname()); err != nil {
		return ""
	}
	u.Fragment = ""
	return u.String()
}

func originFromReferer(referer string) string {
	if referer == "" {
		return ""
	}
	u, err := url.Parse(referer)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return ""
	}
	return u.Scheme + "://" + u.Host
}

func detectHLSDLSiteBucket(referer, mediaHost string) string {
	host := ""
	if referer != "" {
		if u, err := url.Parse(referer); err == nil {
			host = strings.ToLower(u.Hostname())
		}
	}
	if host == "" {
		host = strings.ToLower(strings.TrimSpace(mediaHost))
	}
	switch {
	case strings.Contains(host, "missav") || strings.Contains(host, "surrit"):
		return "missav"
	case strings.Contains(host, "jable"):
		return "jable"
	case strings.Contains(host, "javnoni") || strings.Contains(host, "javhd"):
		return "javhd"
	case strings.Contains(host, "jpodr"):
		return "jpodr"
	default:
		return ""
	}
}

func truncateUTF8Bytes(s string, maxBytes int) string {
	if maxBytes <= 0 || len(s) <= maxBytes {
		return s
	}
	end := 0
	for i := range s {
		_, size := utf8.DecodeRuneInString(s[i:])
		if i+size > maxBytes {
			break
		}
		end = i + size
	}
	return strings.TrimSpace(s[:end])
}

func sanitizeHLSDLTitle(title, quality string) string {
	cleaned := unsafeFilenameChars.ReplaceAllString(title, "_")
	cleaned = strings.TrimSpace(strings.Trim(cleaned, ". "))
	if cleaned == "" {
		cleaned = "video"
	}
	cleanQuality := strings.TrimSpace(unsafeFilenameChars.ReplaceAllString(quality, "_"))
	suffix := ""
	if cleanQuality != "" && !strings.Contains(strings.ToLower(cleaned), strings.ToLower(cleanQuality)) {
		suffix = "_" + cleanQuality
	}
	budget := hlsdlMaxTitleBytes - len(suffix)
	if budget < 32 {
		budget = 32
	}
	cleaned = truncateUTF8Bytes(cleaned, budget)
	cleaned = strings.TrimSpace(strings.Trim(cleaned, ". _"))
	if cleaned == "" {
		cleaned = "video"
	}
	return cleaned + suffix
}

func escapeYTDLPTemplate(name string) string {
	return strings.ReplaceAll(name, "%", "%%")
}

func hlsdlBaseDest() string {
	if dest := strings.TrimSpace(os.Getenv("HLSDL_RCLONE_DEST")); dest != "" {
		return dest
	}
	return defaultRcloneDest
}

func hlsdlAutoSiteSubdirEnabled() bool {
	v := strings.ToLower(strings.TrimSpace(os.Getenv("HLSDL_AUTO_SITE_SUBDIR")))
	return v != "0" && v != "false" && v != "off" && v != "no"
}

func joinRcloneDest(base, subdir string) string {
	base = strings.TrimSpace(base)
	subdir = strings.Trim(strings.TrimSpace(subdir), "/")
	if subdir == "" {
		return base
	}
	if strings.HasSuffix(base, ":") {
		return base + "/" + subdir
	}
	return strings.TrimRight(base, "/") + "/" + subdir
}

func (m *hlsdlManager) resolveRemoteDest(siteBucket string) string {
	m.mu.Lock()
	override := m.destOverride
	m.mu.Unlock()
	if override != "" {
		return override
	}
	base := hlsdlBaseDest()
	if hlsdlAutoSiteSubdirEnabled() && siteBucket != "" {
		return joinRcloneDest(base, siteBucket)
	}
	return base
}

func hlsdlMinFreeBytes() int64 {
	raw := strings.TrimSpace(os.Getenv("HLSDL_MIN_FREE_GIB"))
	if raw == "" {
		return defaultHLSDLMinFreeGiB << 30
	}
	gib, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || gib < 0 {
		return defaultHLSDLMinFreeGiB << 30
	}
	return gib << 30
}

func buildYTDLPArgs(outTmpl string, p HLSDLParsedPayload, proxy string) []string {
	args := []string{
		"--no-warnings",
		"--newline",
		// 显式传空串覆盖环境里可能继承的 HTTP(S)_PROXY，确保阶段 1 无代理直连。
		"--proxy", strings.TrimSpace(proxy),
		"--concurrent-fragments", "8",
		"--merge-output-format", "mp4",
		"-o", outTmpl,
	}
	if p.Referer != "" {
		args = append(args, "--referer", p.Referer)
	}
	if p.Origin != "" {
		args = append(args, "--add-header", "Origin: "+p.Origin)
	}
	if p.UA != "" {
		args = append(args, "--user-agent", p.UA)
	}
	args = append(args, "--", p.URL)
	return args
}

func buildRcloneMoveArgs(localPath, remoteDest, configPath string) []string {
	args := []string{"move"}
	if cfg := strings.TrimSpace(configPath); cfg != "" {
		args = append(args, "--config", cfg)
	}
	args = append(args,
		localPath,
		remoteDest,
		"--retries", "3",
		"--low-level-retries", "5",
		"--stats", "5s",
		"--stats-one-line",
		"--stats-log-level", "NOTICE",
	)
	return args
}

type hlsdlCommandRunner func(ctx context.Context, options processrun.Options, name string, args ...string) (processrun.Result, error)

func hlsdlFFmpegPath() string {
	if p := strings.TrimSpace(os.Getenv("HLSDL_FFMPEG")); p != "" {
		return p
	}
	return "ffmpeg"
}

func buildHLSDLRemuxArgs(inputPath, outputPath string, aacADTSToASC bool) []string {
	args := []string{
		"-y",
		"-fflags", "+genpts",
		"-i", inputPath,
		"-map", "0:v?",
		"-map", "0:a?",
		"-c", "copy",
		"-avoid_negative_ts", "make_zero",
	}
	if aacADTSToASC {
		args = append(args, "-bsf:a", "aac_adtstoasc")
	}
	args = append(args, "-movflags", "+faststart", outputPath)
	return args
}

func hlsdlInputNeedsAACADTSToASC(inputPath string) bool {
	switch strings.ToLower(filepath.Ext(inputPath)) {
	case ".ts", ".m2ts", ".mts", ".aac":
		return true
	default:
		return false
	}
}

// isFaststartMP4 checks whether the file is an MP4 whose moov atom appears
// before mdat (i.e. already seekable over progressive HTTP).
func isFaststartMP4(path string) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || info.Size() < 16 {
		return false
	}
	var hdr [16]byte
	offset := int64(0)
	seenFtyp := false
	for i := 0; i < 64 && offset+8 <= info.Size(); i++ {
		if _, err := f.ReadAt(hdr[:8], offset); err != nil {
			return false
		}
		size := int64(binary.BigEndian.Uint32(hdr[:4]))
		typ := string(hdr[4:8])
		headerLen := int64(8)
		if size == 1 {
			if _, err := f.ReadAt(hdr[8:16], offset+8); err != nil {
				return false
			}
			size = int64(binary.BigEndian.Uint64(hdr[8:16]))
			headerLen = 16
		} else if size == 0 {
			size = info.Size() - offset
		}
		if size < headerLen {
			return false
		}
		switch typ {
		case "ftyp":
			seenFtyp = true
		case "moov":
			return seenFtyp
		case "mdat":
			return false
		}
		if offset+size > info.Size() {
			return false
		}
		offset += size
	}
	return false
}

func hlsdlNeedsRemux(path string) bool {
	if strings.EqualFold(filepath.Ext(path), ".mp4") && isFaststartMP4(path) {
		return false
	}
	return true
}

// remuxHLSDLFile converts a downloaded video into a streamable MP4 (moov at
// front, timestamps starting at zero) using stream copy only. Files that are
// already faststart MP4 are returned unchanged. The input file is removed as
// soon as the remux succeeds so temporary disk usage stays bounded.
func remuxHLSDLFile(ctx context.Context, runner hlsdlCommandRunner, taskID, inputPath, tmpDir string) (string, bool, error) {
	if !hlsdlNeedsRemux(inputPath) {
		return inputPath, false, nil
	}
	info, err := os.Stat(inputPath)
	if err != nil {
		return "", false, err
	}
	if free := hlsdlFreeDiskBytes(tmpDir); free >= 0 && free < info.Size()+hlsdlRemuxFreeMargin {
		return "", false, fmt.Errorf("剩余空间 %s 不足以无损重封装（需要约 %s）", formatHLSDLSize(free), formatHLSDLSize(info.Size()+hlsdlRemuxFreeMargin))
	}
	base := strings.TrimSuffix(filepath.Base(inputPath), filepath.Ext(inputPath))
	finalPath := inputPath
	outputPath := filepath.Join(tmpDir, base+".mp4")
	if strings.EqualFold(filepath.Ext(inputPath), ".mp4") {
		outputPath = filepath.Join(tmpDir, base+".remux.mp4")
	}
	success := false
	defer func() {
		if !success {
			_ = os.Remove(outputPath)
		}
	}()

	run := func(aacADTSToASC bool) (processrun.Result, error) {
		args := buildHLSDLRemuxArgs(inputPath, outputPath, aacADTSToASC)
		remuxCtx, cancel := context.WithTimeout(ctx, hlsdlCommandTimeout)
		defer cancel()
		return runner(remuxCtx, processrun.Options{
			CombinedOutput:   true,
			MaxCombinedBytes: 64 * 1024,
		}, hlsdlFFmpegPath(), args...)
	}

	useBSF := hlsdlInputNeedsAACADTSToASC(inputPath)
	res, err := run(useBSF)
	if err != nil && useBSF {
		_ = os.Remove(outputPath)
		log.Printf("[hlsdl %s] ffmpeg 带 aac_adtstoasc 重封装失败，回退无 bsf 重试: %v", taskID, err)
		res, err = run(false)
	}
	if err != nil {
		tail := hlsdlErrorTail(res.Combined, 600)
		if tail != "" {
			return "", false, fmt.Errorf("%w: %s", err, tail)
		}
		return "", false, err
	}
	outInfo, statErr := os.Stat(outputPath)
	if statErr != nil || outInfo.Size() == 0 {
		if statErr == nil {
			statErr = errors.New("重封装输出为空")
		}
		return "", false, statErr
	}
	if strings.EqualFold(filepath.Ext(inputPath), ".mp4") {
		if err := os.Rename(outputPath, inputPath); err != nil {
			return "", false, err
		}
	} else {
		if err := os.Remove(inputPath); err != nil {
			return "", false, err
		}
		finalPath = outputPath
	}
	success = true
	return finalPath, true, nil
}

func formatHLSDLPlaybackHTML(playURL string) string {
	u := strings.TrimSpace(playURL)
	if u == "" {
		return ""
	}
	return `<a href="` + html.EscapeString(u) + `">OpenList 播放</a>`
}

func collectHLSDLUploadFiles(tmpDir string) ([]string, int64, error) {
	entries, err := os.ReadDir(tmpDir)
	if err != nil {
		return nil, 0, err
	}
	var mp4s, others []string
	var mp4Bytes, otherBytes int64
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		lower := strings.ToLower(name)
		if strings.HasSuffix(lower, ".part") || strings.HasSuffix(lower, ".ytdl") || strings.HasSuffix(lower, ".temp") || strings.HasSuffix(lower, ".aria2") {
			continue
		}
		info, err := entry.Info()
		if err != nil || !info.Mode().IsRegular() || info.Size() == 0 {
			continue
		}
		fullPath := filepath.Join(tmpDir, name)
		if strings.HasSuffix(lower, ".mp4") {
			mp4s = append(mp4s, fullPath)
			mp4Bytes += info.Size()
		} else {
			others = append(others, fullPath)
			otherBytes += info.Size()
		}
	}
	if len(mp4s) > 0 {
		return mp4s, mp4Bytes, nil
	}
	return others, otherBytes, nil
}

func parseYTDLPProgressLine(line string) string {
	m := ytdlpProgressRe.FindStringSubmatch(line)
	if len(m) >= 2 {
		parts := []string{m[1]}
		if len(m) > 2 && m[2] != "" {
			parts = append(parts, m[2])
		}
		if len(m) > 3 && m[3] != "" {
			parts = append(parts, m[3])
		}
		if len(m) > 4 && m[4] != "" {
			parts = append(parts, "ETA "+m[4])
		}
		return strings.Join(parts, " · ")
	}
	return parseFFmpegProgressLine(line)
}

func parseFFmpegProgressLine(line string) string {
	m := ffmpegProgressRe.FindStringSubmatch(line)
	if len(m) < 3 {
		return ""
	}
	sizeStr := strings.Join(strings.Fields(m[1]), "")
	timeStr := m[2]
	if dot := strings.IndexByte(timeStr, '.'); dot > 0 {
		timeStr = timeStr[:dot]
	}
	parts := []string{"已写入 " + sizeStr, timeStr}
	if len(m) > 3 && m[3] != "" && m[3] != "N/A" {
		parts = append(parts, m[3])
	}
	return strings.Join(parts, " · ")
}

func (t *lineProgressTracker) LastSent() time.Time {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.lastSent
}

func hlsdlDirSize(root string) int64 {
	var total int64
	var seen []os.FileInfo
	_ = filepath.Walk(root, func(_ string, info os.FileInfo, err error) error {
		if err != nil || info == nil || info.IsDir() || !info.Mode().IsRegular() {
			return nil
		}
		for _, prev := range seen {
			if os.SameFile(prev, info) {
				return nil
			}
		}
		seen = append(seen, info)
		total += info.Size()
		return nil
	})
	return total
}

func formatHLSDLDirProgressSummary(label string, size int64) string {
	label = strings.TrimSpace(label)
	if label == "" {
		label = "临时占用"
	}
	return label + " " + formatHLSDLSize(size)
}

func startHLSDLDirProgressTicker(ctx context.Context, dir string, interval time.Duration, label string, skipIfRecent func() time.Time, onUpdate func(summary string)) func() {
	if interval <= 0 || onUpdate == nil {
		return func() {}
	}
	tickCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-tickCtx.Done():
				return
			case now := <-ticker.C:
				if skipIfRecent != nil {
					if recent := skipIfRecent(); !recent.IsZero() && now.Sub(recent) < interval {
						continue
					}
				}
				size := hlsdlDirSize(dir)
				if size <= 0 {
					continue
				}
				// Directory size deltas include concurrent source/merge/remux temp
				// files and do not reflect real network download speed, so omit
				// any synthetic rate and rely on yt-dlp structured output for speed.
				onUpdate(formatHLSDLDirProgressSummary(label, size))
			}
		}
	}()
	return func() {
		cancel()
		<-done
	}
}

func parseRcloneProgressLine(line string) string {
	m := rcloneProgressRe.FindStringSubmatch(line)
	if len(m) < 2 {
		return ""
	}
	return strings.TrimSpace(m[1])
}

type lineProgressTracker struct {
	mu       sync.Mutex
	buf      string
	lastSent time.Time
	lastMsg  string
	interval time.Duration
	parse    func(string) string
	onUpdate func(string)
}

func (t *lineProgressTracker) WriteChunk(chunk []byte) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.buf += strings.ReplaceAll(string(chunk), "\r", "\n")
	for {
		idx := strings.IndexByte(t.buf, '\n')
		if idx < 0 {
			if len(t.buf) > 4096 {
				t.buf = t.buf[len(t.buf)-1024:]
			}
			return
		}
		line := strings.TrimSpace(t.buf[:idx])
		t.buf = t.buf[idx+1:]
		if line == "" {
			continue
		}
		summary := t.parse(line)
		if summary == "" || summary == t.lastMsg {
			continue
		}
		now := time.Now()
		if !t.lastSent.IsZero() && now.Sub(t.lastSent) < t.interval {
			continue
		}
		t.lastSent = now
		t.lastMsg = summary
		if t.onUpdate != nil {
			t.onUpdate(summary)
		}
	}
}

func formatHLSDLSize(bytes int64) string {
	const mib = 1024 * 1024
	const gib = 1024 * mib
	if bytes >= gib {
		return fmt.Sprintf("%.2f GiB", float64(bytes)/float64(gib))
	}
	return fmt.Sprintf("%.1f MiB", float64(bytes)/float64(mib))
}

func hlsdlErrorTail(text string, maxRunes int) string {
	text = strings.TrimSpace(text)
	if text == "" {
		return ""
	}
	lines := strings.Split(text, "\n")
	if len(lines) > 8 {
		text = strings.Join(lines[len(lines)-8:], "\n")
	}
	runes := []rune(text)
	if len(runes) > maxRunes {
		text = string(runes[len(runes)-maxRunes:])
	}
	return text
}

func openListDirForRemoteDest(remoteDest, mountPrefix string) string {
	remotePath := ""
	if idx := strings.IndexByte(remoteDest, ':'); idx >= 0 {
		remotePath = remoteDest[idx+1:]
	} else {
		remotePath = remoteDest
	}
	mountPrefix = strings.Trim(strings.TrimSpace(mountPrefix), "/")
	remotePath = strings.Trim(strings.TrimSpace(remotePath), "/")
	switch {
	case mountPrefix != "" && remotePath != "":
		return "/" + mountPrefix + "/" + remotePath
	case mountPrefix != "":
		return "/" + mountPrefix
	case remotePath != "":
		return "/" + remotePath
	default:
		return "/"
	}
}

func buildOpenListPlaybackURL(publicBase, openListDir, filename string) string {
	publicBase = strings.TrimRight(strings.TrimSpace(publicBase), "/")
	if publicBase == "" || strings.TrimSpace(filename) == "" {
		return ""
	}
	var segments []string
	for _, seg := range strings.Split(strings.Trim(openListDir, "/"), "/") {
		if seg != "" {
			segments = append(segments, url.PathEscape(seg))
		}
	}
	segments = append(segments, url.PathEscape(filename))
	return publicBase + "/" + strings.Join(segments, "/")
}

func refreshOpenListCache(ctx context.Context, client *http.Client, apiBase, token, openListDir string) error {
	apiBase = strings.TrimRight(strings.TrimSpace(apiBase), "/")
	if apiBase == "" {
		return nil
	}
	payload, err := json.Marshal(struct {
		Path    string `json:"path"`
		Refresh bool   `json:"refresh"`
		Page    int    `json:"page"`
		PerPage int    `json:"per_page"`
	}{
		Path:    openListDir,
		Refresh: true,
		Page:    1,
		PerPage: 1,
	})
	if err != nil {
		return err
	}
	reqCtx, cancel := context.WithTimeout(ctx, hlsdlOpenListReqTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, apiBase+"/api/fs/list", bytes.NewReader(payload))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	if t := strings.TrimSpace(token); t != "" {
		req.Header.Set("Authorization", t)
	}
	if client == nil {
		client = &http.Client{Timeout: hlsdlOpenListReqTimeout}
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("OpenList API HTTP %d", resp.StatusCode)
	}
	var result struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return err
	}
	if result.Code != 200 {
		return fmt.Errorf("OpenList API code=%d msg=%s", result.Code, result.Message)
	}
	return nil
}

func fetchOpenListFileSign(ctx context.Context, client *http.Client, apiBase, token, openListFilePath string) (string, error) {
	apiBase = strings.TrimRight(strings.TrimSpace(apiBase), "/")
	if apiBase == "" || strings.TrimSpace(openListFilePath) == "" {
		return "", nil
	}
	payload, err := json.Marshal(struct {
		Path     string `json:"path"`
		Password string `json:"password"`
	}{
		Path: openListFilePath,
	})
	if err != nil {
		return "", err
	}
	reqCtx, cancel := context.WithTimeout(ctx, hlsdlOpenListReqTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, apiBase+"/api/fs/get", bytes.NewReader(payload))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	if t := strings.TrimSpace(token); t != "" {
		req.Header.Set("Authorization", t)
	}
	if client == nil {
		client = &http.Client{Timeout: hlsdlOpenListReqTimeout}
	}
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("OpenList API HTTP %d", resp.StatusCode)
	}
	var result struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
		Data    struct {
			Sign string `json:"sign"`
		} `json:"data"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return "", err
	}
	if result.Code != 200 {
		return "", fmt.Errorf("OpenList API code=%d msg=%s", result.Code, result.Message)
	}
	return strings.TrimSpace(result.Data.Sign), nil
}

func buildOpenListDirectURL(publicBase, openListFilePath, sign string) string {
	publicBase = strings.TrimRight(strings.TrimSpace(publicBase), "/")
	sign = strings.TrimSpace(sign)
	if publicBase == "" || strings.TrimSpace(openListFilePath) == "" || sign == "" {
		return ""
	}
	var segments []string
	segments = append(segments, "d")
	for _, seg := range strings.Split(strings.Trim(openListFilePath, "/"), "/") {
		if seg != "" {
			segments = append(segments, url.PathEscape(seg))
		}
	}
	return publicBase + "/" + strings.Join(segments, "/") + "?sign=" + url.QueryEscape(sign)
}

func filterPublicURL(raw string) string {
	u := strings.TrimSpace(raw)
	if u == "" || !delivery.IsPubliclyRoutableURL(u) {
		return ""
	}
	return u
}

func (h *Handler) postUploadOpenList(ctx context.Context, taskID, remoteDest string, files []string) (string, string) {
	if len(files) == 0 {
		return "", ""
	}
	filename := filepath.Base(files[0])
	if h.openListLinks != nil {
		webURL, directURL, err := h.openListLinks.ResolvePlaybackLinks(ctx, remoteDest, filename)
		webURL = filterPublicURL(webURL)
		directURL = filterPublicURL(directURL)
		if err != nil {
			var pbErr *delivery.PlaybackLinkError
			if errors.As(err, &pbErr) && pbErr != nil {
				stage := strings.TrimSpace(pbErr.Stage)
				if stage == "" {
					stage = "unknown"
				}
				log.Printf("[hlsdl %s] OpenList 播放链接解析受阻 stage=%s", taskID, stage)
				// Only missing_sign confirms the file exists on OpenList; never emit
				// a web button when missing_file, refresh, or get failed.
				if stage == "missing_sign" {
					return webURL, ""
				}
				return "", ""
			}
			log.Printf("[hlsdl %s] OpenList 播放链接解析失败 stage=other", taskID)
			return "", ""
		}
		if webURL != "" || directURL != "" {
			return webURL, directURL
		}
	}
	apiBase := strings.TrimSpace(os.Getenv("HLSDL_OPENLIST_API"))
	token := strings.TrimSpace(os.Getenv("HLSDL_OPENLIST_TOKEN"))
	publicURL := strings.TrimSpace(os.Getenv("HLSDL_OPENLIST_PUBLIC_URL"))
	mountPrefix := strings.TrimSpace(os.Getenv("HLSDL_OPENLIST_MOUNT"))
	if apiBase == "" && (token != "" || publicURL != "" || mountPrefix != "") {
		apiBase = defaultOpenListAPIBase()
	}
	openListDir := openListDirForRemoteDest(remoteDest, mountPrefix)
	openListFilePath := strings.TrimRight(openListDir, "/") + "/" + filename
	if openListDir == "/" {
		openListFilePath = "/" + filename
	}
	sign := ""
	if apiBase != "" {
		if err := refreshOpenListCache(ctx, nil, apiBase, token, openListDir); err != nil {
			log.Printf("[hlsdl %s] 刷新 OpenList 缓存失败 stage=refresh", taskID)
			return "", ""
		}
		log.Printf("[hlsdl %s] 已刷新 OpenList 目录缓存", taskID)
		s, err := fetchOpenListFileSign(ctx, nil, apiBase, token, openListFilePath)
		if err != nil {
			log.Printf("[hlsdl %s] 获取 OpenList 直链签名失败 stage=get_sign", taskID)
			return "", ""
		}
		sign = s
	}
	if !delivery.IsPubliclyRoutableURL(publicURL) {
		return "", ""
	}
	webURL := filterPublicURL(buildOpenListPlaybackURL(publicURL, openListDir, filename))
	directURL := filterPublicURL(buildOpenListDirectURL(publicURL, openListFilePath, sign))
	return webURL, directURL
}

func buildHLSDLArchiveCard(taskID string, p HLSDLParsedPayload, totalBytes int64, dlElapsed, upElapsed, totalElapsed time.Duration, remoteDest string, filenames []string, remuxedAny bool, webURL, directURL string) ArchiveCard {
	faststartStatus := "已是 faststart"
	if remuxedAny {
		faststartStatus = "已重封装"
	}
	var b, plain strings.Builder
	b.WriteString("🎬 " + hlsdlTitleCode(escapeBotHTML(p.Title)))
	b.WriteString("\n任务编号：<code>" + escapeBotHTML(taskID) + "</code>")
	b.WriteString(fmt.Sprintf("\n大小：%s（下载 %s / 上传 %s / 总计 %s）", formatHLSDLSize(totalBytes), dlElapsed, upElapsed, totalElapsed))
	b.WriteString("\nfaststart：" + faststartStatus)
	destLabel := strings.TrimRight(remoteDest, "/") + "/" + strings.Join(filenames, ", ")
	b.WriteString("\n目标：<code>" + escapeBotHTML(destLabel) + "</code>")

	plain.WriteString("🎬 " + p.Title)
	plain.WriteString("\n任务编号：" + taskID)
	plain.WriteString(fmt.Sprintf("\n大小：%s（下载 %s / 上传 %s / 总计 %s）", formatHLSDLSize(totalBytes), dlElapsed, upElapsed, totalElapsed))
	plain.WriteString("\nfaststart：" + faststartStatus)
	plain.WriteString("\n目标：" + destLabel)

	if strings.TrimSpace(webURL) != "" {
		b.WriteString("\n网页入口：<a href=\"" + escapeBotHTMLAttr(strings.TrimSpace(webURL)) + "\">OpenList 网页</a>")
		plain.WriteString("\n网页入口：" + strings.TrimSpace(webURL))
	}
	if strings.TrimSpace(directURL) != "" {
		b.WriteString("\nVLC 直链：<a href=\"" + escapeBotHTMLAttr(strings.TrimSpace(directURL)) + "\">VLC 直链</a>")
		plain.WriteString("\nVLC 直链：" + strings.TrimSpace(directURL))
	}
	const footer = "\n\n#tgbot #hlsdl_tg"
	b.WriteString(footer)
	plain.WriteString(footer)
	return ArchiveCard{
		Text:      b.String(),
		PlainText: plain.String(),
		WebURL:    strings.TrimSpace(webURL),
		DirectURL: strings.TrimSpace(directURL),
	}
}

func hlsdlTitleCode(title string) string {
	return "<code>" + title + "</code>"
}

// hlsdlFallbackDetail converts an ArchiveCard into clean detail text for
// notifyHLSDL so the fallback path neither double-escapes HTML entities nor
// appends duplicate bottom hashtags alongside notifyfmt.TaskStage's header.
func hlsdlFallbackDetail(card ArchiveCard) string {
	detail := strings.TrimSpace(card.PlainText)
	if detail == "" {
		detail = strings.TrimSpace(card.Text)
	}
	detail = strings.TrimSuffix(detail, "\n\n#tgbot #hlsdl_tg")
	return strings.TrimSpace(detail)
}

func (h *Handler) notifyHLSDL(chat tasks.Target, taskID, action, detail string) {
	if h.notifier == nil || chat.ID == 0 {
		return
	}
	text := notifyfmt.TaskStage("tgbot", "hlsdl-tg", action, taskID, time.Now())
	if strings.TrimSpace(detail) != "" {
		text += "\n" + detail
	}
	ctx, cancel := context.WithTimeout(context.Background(), hlsdlNotifyTimeout)
	defer cancel()
	if err := h.notifier.SendProgress(ctx, chat, text); err != nil {
		log.Printf("[hlsdl %s] 发送 TG 回执失败: %v", taskID, err)
	}
}

func (h *Handler) handleHLSDLCommand(args []string) (string, error) {
	mgr := h.hlsdlMgr()
	if len(args) == 0 || strings.EqualFold(args[0], "status") {
		return mgr.formatStatus(), nil
	}
	sub := strings.ToLower(strings.TrimSpace(args[0]))
	switch sub {
	case "cancel":
		target := ""
		if len(args) >= 2 {
			target = strings.TrimSpace(args[1])
		}
		return mgr.cancelJob(target), nil
	case "dest":
		if len(args) == 1 {
			return mgr.formatDest(), nil
		}
		destArg := strings.TrimSpace(args[1])
		if strings.EqualFold(destArg, "reset") || strings.EqualFold(destArg, "default") {
			mgr.mu.Lock()
			mgr.destOverride = ""
			mgr.mu.Unlock()
			return fmt.Sprintf("✅ 已恢复默认上传目录：%s（自动按站点分子目录：%t）", hlsdlBaseDest(), hlsdlAutoSiteSubdirEnabled()), nil
		}
		if strings.HasPrefix(destArg, "-") || !rcloneRemoteRe.MatchString(destArg) {
			return "⚠️ 无效远端目录，格式示例：/hlsdl dest teldrive:/NSFW/autovideo 或 /hlsdl dest gdrive:/Videos（恢复默认用 /hlsdl dest reset）", nil
		}
		mgr.mu.Lock()
		mgr.destOverride = destArg
		mgr.mu.Unlock()
		return fmt.Sprintf("✅ 已临时切换上传目录为：%s（不再自动追加站点子目录；恢复默认用 /hlsdl dest reset）", destArg), nil
	default:
		return "用法：\n/hlsdl status — 查看当前与排队中的 HLSDL 任务\n/hlsdl cancel [task_id|all] — 取消指定任务（省略参数取消当前运行任务）\n/hlsdl dest [remote:path|reset] — 查看/临时切换上传目录", nil
	}
}

func (m *hlsdlManager) formatDest() string {
	m.mu.Lock()
	override := m.destOverride
	m.mu.Unlock()
	if override != "" {
		return fmt.Sprintf("📂 当前临时上传目录：%s\n默认目录：%s（自动按站点分子目录：%t）\n恢复默认：/hlsdl dest reset", override, hlsdlBaseDest(), hlsdlAutoSiteSubdirEnabled())
	}
	return fmt.Sprintf("📂 当前上传目录：%s（自动按站点分子目录：%t）\n临时切换：/hlsdl dest <remote:path>", hlsdlBaseDest(), hlsdlAutoSiteSubdirEnabled())
}

func (m *hlsdlManager) formatStatus() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	var lines []string
	if m.destOverride != "" {
		lines = append(lines, fmt.Sprintf("📂 临时目录：%s", m.destOverride))
	} else {
		lines = append(lines, fmt.Sprintf("📂 默认目录：%s（按站点分目录：%t）", hlsdlBaseDest(), hlsdlAutoSiteSubdirEnabled()))
	}
	if len(m.order) == 0 {
		lines = append(lines, "当前没有运行或排队中的 HLSDL 任务。")
		return strings.Join(lines, "\n")
	}
	lines = append(lines, fmt.Sprintf("📋 活动任务（%d）：", len(m.order)))
	for _, id := range m.order {
		job, ok := m.jobs[id]
		if !ok {
			continue
		}
		elapsed := time.Since(job.QueuedAt).Round(time.Second)
		if !job.StartedAt.IsZero() {
			elapsed = time.Since(job.StartedAt).Round(time.Second)
		}
		prog := ""
		if job.Progress != "" {
			prog = " · " + job.Progress
		}
		lines = append(lines, fmt.Sprintf("• %s | %s%s (%s)\n  🎬 %s → %s", job.ID, job.Stage, prog, elapsed, job.Title, job.Dest))
	}
	lines = append(lines, "取消任务：/hlsdl cancel <task_id>（或 /hlsdl cancel 取消当前任务）")
	return strings.Join(lines, "\n")
}

func (m *hlsdlManager) cancelJob(target string) string {
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.order) == 0 {
		return "当前没有可取消的 HLSDL 任务。"
	}
	if strings.EqualFold(target, "all") {
		count := 0
		for _, id := range m.order {
			if job, ok := m.jobs[id]; ok {
				job.Canceled = true
				job.Stage = "取消中"
				if job.CancelFunc != nil {
					job.CancelFunc()
				}
				count++
			}
		}
		return fmt.Sprintf("🛑 已发送取消信号给全部 %d 个 HLSDL 任务。", count)
	}
	var job *hlsdlJob
	if target == "" {
		job = m.jobs[m.order[0]]
	} else {
		job = m.jobs[target]
	}
	if job == nil {
		return fmt.Sprintf("⚠️ 未找到任务 %s，请用 /hlsdl status 查看编号。", target)
	}
	job.Canceled = true
	job.Stage = "取消中"
	if job.CancelFunc != nil {
		job.CancelFunc()
	}
	return fmt.Sprintf("🛑 已发送取消信号：%s（%s）", job.ID, job.Title)
}

func (m *hlsdlManager) registerJob(job *hlsdlJob) (existingID string, ok bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if id, exists := m.activeURLs[job.URL]; exists {
		return id, false
	}
	m.activeURLs[job.URL] = job.ID
	m.jobs[job.ID] = job
	m.order = append(m.order, job.ID)
	return "", true
}

func (m *hlsdlManager) unregisterJob(taskID, mediaURL string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.activeURLs[mediaURL] == taskID {
		delete(m.activeURLs, mediaURL)
	}
	delete(m.jobs, taskID)
	for i, id := range m.order {
		if id == taskID {
			m.order = append(m.order[:i], m.order[i+1:]...)
			break
		}
	}
}

func (m *hlsdlManager) updateJob(taskID, stage, progress string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if job, ok := m.jobs[taskID]; ok {
		if stage != "" {
			job.Stage = stage
		}
		if progress != "" {
			job.Progress = progress
		}
	}
}

func (m *hlsdlManager) isCanceled(taskID string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	job, ok := m.jobs[taskID]
	return !ok || job.Canceled
}

func (h *Handler) handleHLSDLPayload(_ context.Context, chat tasks.Target, userID int64, raw string) (string, error) {
	payload, err := parseHLSDLPayload(raw)
	if err != nil {
		return "⚠️ 无法识别 HLSDL 载荷：" + err.Error(), nil
	}
	mgr := h.hlsdlMgr()
	taskID := fmt.Sprintf("hlsdl-%s", strconv.FormatInt(time.Now().UnixNano(), 36))
	remoteDest := mgr.resolveRemoteDest(payload.SiteBucket)

	baseCtx := h.lifecycleCtx
	if baseCtx == nil {
		baseCtx = context.Background()
	}
	jobCtx, cancel := context.WithCancel(baseCtx)
	job := &hlsdlJob{
		ID:         taskID,
		Title:      payload.Title,
		URL:        payload.URL,
		Dest:       remoteDest,
		Stage:      "排队中",
		QueuedAt:   time.Now(),
		CancelFunc: cancel,
	}
	if existingID, ok := mgr.registerJob(job); !ok {
		cancel()
		return fmt.Sprintf("⏳ 该 HLSDL 任务已在排队或执行中（任务编号：<code>%s</code>），未重复入队", existingID), nil
	}
	busy := len(mgr.sem) > 0

	// 异步单并发执行 yt-dlp（默认显式无代理）下载 + rclone move 上传至 remoteDest
	go h.runHLSDLJob(jobCtx, cancel, taskID, chat, userID, payload, remoteDest, busy)

	mode := "yt-dlp / 无代理"
	if strings.TrimSpace(os.Getenv("HLSDL_PROXY")) != "" {
		mode = "yt-dlp / 自定义代理"
	}
	if payload.RequestedEngine != "" && !strings.EqualFold(payload.RequestedEngine, "yt-dlp") {
		mode += "（阶段1固定 yt-dlp）"
	}
	status := fmt.Sprintf("入队（%s → %s）", mode, remoteDest)
	if busy {
		status = fmt.Sprintf("入队等待前一任务完成（%s → %s）", mode, remoteDest)
	}
	ack := notifyfmt.TaskStage("tgbot", "hlsdl-tg", status, taskID, time.Now())
	return fmt.Sprintf("%s\n🎬 %s", ack, hlsdlTitleCode(payload.Title)), nil
}

func (h *Handler) runHLSDLJob(jobCtx context.Context, cancel context.CancelFunc, taskID string, chat tasks.Target, _ int64, p HLSDLParsedPayload, remoteDest string, waited bool) {
	mgr := h.hlsdlMgr()
	defer cancel()
	defer mgr.unregisterJob(taskID, p.URL)

	// 串行锁：避免多部 3+ GiB 视频同时写入 40 GB VPS 临时目录导致爆盘。
	select {
	case mgr.sem <- struct{}{}:
		defer func() { <-mgr.sem }()
	case <-jobCtx.Done():
		log.Printf("[hlsdl %s] 排队阶段已取消", taskID)
		h.notifyHLSDL(chat, taskID, "任务已取消", "🎬 "+hlsdlTitleCode(p.Title))
		return
	}

	if mgr.isCanceled(taskID) || jobCtx.Err() != nil {
		h.notifyHLSDL(chat, taskID, "任务已取消", "🎬 "+hlsdlTitleCode(p.Title))
		return
	}

	mgr.mu.Lock()
	if job, ok := mgr.jobs[taskID]; ok {
		job.StartedAt = time.Now()
		job.Stage = "准备中"
	}
	mgr.mu.Unlock()

	if err := validateHLSDLResolvedIPs(jobCtx, p.URL); err != nil {
		log.Printf("[hlsdl %s] SSRF 拦截: %v", taskID, err)
		h.notifyHLSDL(chat, taskID, "任务失败：安全校验未通过", fmt.Sprintf("🎬 %s\n%s", hlsdlTitleCode(p.Title), err.Error()))
		return
	}

	tmpRoot := strings.TrimSpace(os.Getenv("HLSDL_TMP_DIR"))
	tmpDir, err := os.MkdirTemp(tmpRoot, hlsdlTempPrefix+"*")
	if err != nil {
		log.Printf("[hlsdl %s] 创建临时目录失败: %v", taskID, err)
		h.notifyHLSDL(chat, taskID, "任务失败：创建临时目录失败", err.Error())
		return
	}
	defer func() {
		if err := os.RemoveAll(tmpDir); err != nil {
			log.Printf("[hlsdl %s] 清理临时目录失败: %v", taskID, err)
		}
	}()

	minFree := hlsdlMinFreeBytes()
	if free := hlsdlFreeDiskBytes(tmpDir); free >= 0 && free < minFree {
		msg := fmt.Sprintf("可用空间 %s 低于准入线 %s，已跳过下载", formatHLSDLSize(free), formatHLSDLSize(minFree))
		log.Printf("[hlsdl %s] %s", taskID, msg)
		h.notifyHLSDL(chat, taskID, "任务失败：磁盘剩余空间不足", fmt.Sprintf("🎬 %s\n%s", hlsdlTitleCode(p.Title), msg))
		return
	}

	mgr.updateJob(taskID, "下载中", "")
	if waited {
		h.notifyHLSDL(chat, taskID, "开始下载（yt-dlp）", "🎬 "+hlsdlTitleCode(p.Title))
	}

	outTmpl := filepath.Join(tmpDir, escapeYTDLPTemplate(p.Title)+".%(ext)s")
	proxy := strings.TrimSpace(os.Getenv("HLSDL_PROXY"))
	args := buildYTDLPArgs(outTmpl, p, proxy)

	startAll := time.Now()
	log.Printf("[hlsdl %s] 启动 yt-dlp 下载: title=%s referer=%s origin=%s proxySet=%t", taskID, p.Title, p.Referer, p.Origin, proxy != "")

	dlTracker := &lineProgressTracker{
		interval: hlsdlProgressInterval,
		parse:    parseYTDLPProgressLine,
		onUpdate: func(summary string) {
			mgr.updateJob(taskID, "下载中", summary)
			h.notifyHLSDL(chat, taskID, "下载进度："+summary, "")
		},
	}
	ytCtx, ytCancel := context.WithTimeout(jobCtx, hlsdlCommandTimeout)
	stopDLTicker := startHLSDLDirProgressTicker(ytCtx, tmpDir, hlsdlProgressInterval, "临时占用", dlTracker.LastSent, func(summary string) {
		mgr.updateJob(taskID, "下载中", summary)
		h.notifyHLSDL(chat, taskID, "下载进度："+summary, "")
	})
	ytRes, err := processrun.RunWithOptions(ytCtx, processrun.Options{
		CombinedOutput:   true,
		MaxCombinedBytes: 64 * 1024,
		OnOutput:         dlTracker.WriteChunk,
	}, "yt-dlp", args...)
	stopDLTicker()
	ytCancel()
	dlElapsed := time.Since(startAll).Round(time.Second)
	if err != nil {
		if mgr.isCanceled(taskID) || errors.Is(jobCtx.Err(), context.Canceled) {
			log.Printf("[hlsdl %s] 下载已取消 (%s)", taskID, dlElapsed)
			h.notifyHLSDL(chat, taskID, "任务已取消", fmt.Sprintf("🎬 %s（下载阶段中止，耗时 %s）", hlsdlTitleCode(p.Title), dlElapsed))
			return
		}
		tail := hlsdlErrorTail(ytRes.Combined, 600)
		log.Printf("[hlsdl %s] yt-dlp 失败 (%s): %v | output=%s", taskID, dlElapsed, err, tail)
		detail := fmt.Sprintf("🎬 %s\n耗时：%s\n%s", hlsdlTitleCode(p.Title), dlElapsed, err.Error())
		if tail != "" {
			detail += "\n" + tail
		}
		h.notifyHLSDL(chat, taskID, "下载失败", detail)
		return
	}

	files, totalBytes, err := collectHLSDLUploadFiles(tmpDir)
	if err != nil || len(files) == 0 {
		log.Printf("[hlsdl %s] 未找到有效输出文件: err=%v count=%d", taskID, err, len(files))
		h.notifyHLSDL(chat, taskID, "下载失败：未找到有效输出文件", "🎬 "+hlsdlTitleCode(p.Title))
		return
	}

	remuxedAny := false
	for i, localPath := range files {
		if !hlsdlNeedsRemux(localPath) {
			continue
		}
		mgr.updateJob(taskID, "重封装中", "")
		log.Printf("[hlsdl %s] 开始无损重封装 MP4: %s", taskID, filepath.Base(localPath))
		h.notifyHLSDL(chat, taskID, "开始重封装（无损 faststart）", "")
		stopRemuxTicker := startHLSDLDirProgressTicker(jobCtx, tmpDir, hlsdlProgressInterval, "重封装临时占用", nil, func(summary string) {
			mgr.updateJob(taskID, "重封装中", summary)
			h.notifyHLSDL(chat, taskID, "重封装进度："+summary, "")
		})
		finalPath, remuxed, err := remuxHLSDLFile(jobCtx, processrun.RunWithOptions, taskID, localPath, tmpDir)
		stopRemuxTicker()
		if err != nil {
			if mgr.isCanceled(taskID) || errors.Is(jobCtx.Err(), context.Canceled) {
				log.Printf("[hlsdl %s] 重封装已取消", taskID)
				h.notifyHLSDL(chat, taskID, "任务已取消", fmt.Sprintf("🎬 %s（重封装阶段中止）", hlsdlTitleCode(p.Title)))
				return
			}
			log.Printf("[hlsdl %s] ffmpeg 无损重封装失败: %v", taskID, err)
			h.notifyHLSDL(chat, taskID, "重封装失败", fmt.Sprintf("🎬 %s\n%s", hlsdlTitleCode(p.Title), err.Error()))
			return
		}
		if remuxed {
			remuxedAny = true
			files[i] = finalPath
		}
	}
	if remuxedAny {
		totalBytes = 0
		for _, f := range files {
			if info, statErr := os.Stat(f); statErr == nil {
				totalBytes += info.Size()
			}
		}
	}

	mgr.updateJob(taskID, "上传中", "")
	h.notifyHLSDL(chat, taskID, fmt.Sprintf("下载完成（%s，%s），开始上传 → %s", formatHLSDLSize(totalBytes), dlElapsed, remoteDest), "")

	rcloneCfg := strings.TrimSpace(os.Getenv("HLSDL_RCLONE_CONFIG"))
	upStart := time.Now()
	for _, localPath := range files {
		rcArgs := buildRcloneMoveArgs(localPath, remoteDest, rcloneCfg)
		log.Printf("[hlsdl %s] 启动 rclone move: %s -> %s", taskID, localPath, remoteDest)
		upTracker := &lineProgressTracker{
			interval: hlsdlProgressInterval,
			parse:    parseRcloneProgressLine,
			onUpdate: func(summary string) {
				mgr.updateJob(taskID, "上传中", summary)
				h.notifyHLSDL(chat, taskID, "上传进度："+summary, "")
			},
		}
		rcCtx, rcCancel := context.WithTimeout(jobCtx, hlsdlCommandTimeout)
		rcRes, err := processrun.RunWithOptions(rcCtx, processrun.Options{
			CombinedOutput:   true,
			MaxCombinedBytes: 64 * 1024,
			OnOutput:         upTracker.WriteChunk,
		}, "rclone", rcArgs...)
		rcCancel()
		if err != nil {
			if mgr.isCanceled(taskID) || errors.Is(jobCtx.Err(), context.Canceled) {
				log.Printf("[hlsdl %s] 上传已取消", taskID)
				h.notifyHLSDL(chat, taskID, "任务已取消", fmt.Sprintf("🎬 %s（上传阶段中止）", hlsdlTitleCode(p.Title)))
				return
			}
			tail := hlsdlErrorTail(rcRes.Combined, 600)
			log.Printf("[hlsdl %s] rclone move 失败: %v | output=%s", taskID, err, tail)
			detail := fmt.Sprintf("🎬 %s\n目标：%s\n%s", hlsdlTitleCode(p.Title), remoteDest, err.Error())
			if tail != "" {
				detail += "\n" + tail
			}
			h.notifyHLSDL(chat, taskID, "上传失败", detail)
			return
		}
	}
	upElapsed := time.Since(upStart).Round(time.Second)
	totalElapsed := time.Since(startAll).Round(time.Second)

	webURL, directURL := h.postUploadOpenList(jobCtx, taskID, remoteDest, files)
	log.Printf("[hlsdl %s] 下载并上传完成: size=%s dl=%s up=%s remuxed=%t hasWeb=%t hasDirect=%t", taskID, formatHLSDLSize(totalBytes), dlElapsed, upElapsed, remuxedAny, webURL != "", directURL != "")

	var names []string
	for _, f := range files {
		names = append(names, filepath.Base(f))
	}
	card := buildHLSDLArchiveCard(taskID, p, totalBytes, dlElapsed, upElapsed, totalElapsed, remoteDest, names, remuxedAny, webURL, directURL)
	if sender, ok := h.notifier.(ArchiveCardSender); ok && chat.ID != 0 {
		notifyCtx, notifyCancel := context.WithTimeout(context.Background(), hlsdlNotifyTimeout)
		err := sender.SendArchiveCard(notifyCtx, chat, card)
		notifyCancel()
		if err != nil {
			log.Printf("[hlsdl %s] 发送 HLSDL 完成卡片失败，回退进度通知", taskID)
			h.notifyHLSDL(chat, taskID, "任务完成", hlsdlFallbackDetail(card))
		}
		return
	}
	h.notifyHLSDL(chat, taskID, "任务完成", hlsdlFallbackDetail(card))
}
