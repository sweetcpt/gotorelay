package worker

import (
	"context"
	"log"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	deliveryruntime "gotobot/internal/delivery"
	"gotobot/internal/scheduler/tasks"
)

var (
	tiktokTitleHashtag = regexp.MustCompile(`#[\pL\pN_]+`)
	tiktokCaptionTag   = regexp.MustCompile(`#([^\s\pZ#]+)`)
	tiktokAccountID    = regexp.MustCompile(`^[a-zA-Z0-9_.]+$`)
	tiktokVideoID      = regexp.MustCompile(`^[0-9]+$`)
)

func tikTokBilibiliSourceURL(task tasks.Task, sourceURL string) string {
	if parsed, err := url.Parse(sourceURL); err == nil && parsed.Scheme == "https" && parsed.User == nil && parsed.Port() == "" {
		host := strings.ToLower(parsed.Hostname())
		if host == "tiktok.com" || strings.HasSuffix(host, ".tiktok.com") {
			return sourceURL
		}
	}
	source := task.RoutingSource()
	account := strings.TrimPrefix(source.Account, "@")
	if tiktokAccountID.MatchString(account) && tiktokVideoID.MatchString(source.ContentID) {
		return "https://www.tiktok.com/@" + account + "/video/" + source.ContentID
	}
	return ""
}

func configureTikTokBilibili(req *deliveryruntime.Request, task tasks.Task, delivery tasks.Delivery) {
	sourceURL := tikTokBilibiliSourceURL(task, req.SourceURL)
	caption := strings.TrimSpace(task.Text)
	if task.ProducerID == "collector" && sourceURL != "" {
		if caption == sourceURL {
			caption = ""
		} else {
			caption = strings.TrimSuffix(caption, "\n\n"+sourceURL)
		}
	}
	firstLine, _, _ := strings.Cut(caption, "\n")
	firstLine = strings.TrimSpace(firstLine)
	titleText := strings.TrimSpace(tiktokTitleHashtag.ReplaceAllString(firstLine, ""))
	if titleText == "" {
		titleText = firstLine
	}
	if titleText == "" {
		titleText = "视频更新_" + task.RoutingSource().ContentID
	}
	template := delivery.TitleTemplate
	if strings.TrimSpace(template) == "" {
		template = "【{person}】{text}"
	}
	title := []rune(renderDeliveryTemplate(template, task, delivery, "{text}", titleText, "{source_url}", sourceURL))
	req.Title = string(title)
	if len(title) > 80 {
		req.Title = string(title[:74]) + "..."
	}
	if strings.TrimSpace(delivery.Description) == "" {
		req.Description = caption
		if sourceURL != "" {
			req.Description += "\n\n源视频: " + sourceURL
		}
	} else {
		req.Description = renderDeliveryTemplate(delivery.Description, task, delivery, "{text}", caption, "{source_url}", sourceURL)
	}
	req.Tags = nil
	for _, tag := range delivery.Tags {
		if tag = strings.TrimSpace(tag); tag != "" && !slices.Contains(req.Tags, tag) {
			req.Tags = append(req.Tags, tag)
		}
	}
	for _, match := range tiktokCaptionTag.FindAllStringSubmatch(caption, -1) {
		if tag := match[1]; !slices.Contains(req.Tags, tag) {
			req.Tags = append(req.Tags, tag)
		}
	}
	req.SourceURL = sourceURL
	if req.Partition <= 0 {
		req.Partition = 20
	}
	if strings.TrimSpace(req.BilibiliLine) == "" {
		req.BilibiliLine = "tx"
	}
	if strings.TrimSpace(req.BilibiliSubmit) == "" {
		req.BilibiliSubmit = "web"
	}
}

func (w *Worker) tikTokBilibiliCover(ctx context.Context, video string) (string, func()) {
	if strings.TrimSpace(w.ffmpegPath) == "" {
		return "", func() {}
	}
	dir, err := os.MkdirTemp("", "gotorelay-tiktok-cover-")
	if err != nil {
		return "", func() {}
	}
	cleanup := func() {
		_ = os.Remove(filepath.Join(dir, "cover.jpg"))
		_ = os.Remove(dir)
	}
	filter := "scale=1920:1080:force_original_aspect_ratio=increase,crop=1920:1080,setsar=1"
	if w.ffprobePath != "" {
		probe, cancel := context.WithTimeout(ctx, 15*time.Second)
		out, err := w.runExternal(probe, w.ffprobePath, "-v", "error", "-select_streams", "v:0", "-show_entries", "stream=width,height", "-of", "csv=p=0", video)
		cancel()
		width, height, ok := strings.Cut(strings.TrimSpace(out), ",")
		wi, werr := strconv.Atoi(width)
		hi, herr := strconv.Atoi(height)
		if err == nil && ok && werr == nil && herr == nil && hi > wi {
			filter = "split[bg][fg];[bg]scale=1920:1080,setsar=1,gblur=sigma=20[blur];[fg]scale=1920:1080:force_original_aspect_ratio=decrease,setsar=1[fit];[blur][fit]overlay=(W-w)/2:(H-h)/2"
		}
	}
	path := filepath.Join(dir, "cover.jpg")
	probe, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	if _, err := w.runExternal(probe, w.ffmpegPath, "-nostdin", "-v", "error", "-ss", "2", "-i", video, "-frames:v", "1", "-vf", filter, "-y", path); err == nil {
		if info, err := os.Stat(path); err == nil && info.Mode().IsRegular() && info.Size() > 0 {
			return path, cleanup
		}
	}
	cleanup()
	log.Print("TikTok Bilibili cover generation failed; using platform cover")
	return "", func() {}
}
