// Package notifyfmt holds the shared compact notification format used by task
// stages, collector notices and the live reminder. It is a leaf package so both
// the notification queue and the collectors can use it without an import cycle.
package notifyfmt

import (
	"fmt"
	"strings"
	"time"
	"unicode"
)

var jstZone = time.FixedZone("JST", 9*60*60)

// Event keeps producer data separate from its Telegram presentation.
type Event struct {
	Character  string    `json:"character"`
	Platform   string    `json:"platform"`
	Stage      string    `json:"stage"`
	OccurredAt time.Time `json:"occurred_at"`
	TaskID     string    `json:"task_id,omitempty"`
	Status     string    `json:"status,omitempty"`
	Error      string    `json:"error,omitempty"`
}

func (e Event) Format() string {
	action := strings.TrimSpace(e.Stage)
	if strings.EqualFold(e.Status, "uncertain") {
		action = "转发待确认"
		if strings.TrimSpace(e.Error) != "" {
			action += "：" + concise(e.Error)
		}
	} else if strings.EqualFold(e.Status, "failed") && strings.TrimSpace(e.Error) != "" {
		action += "：" + concise(e.Error)
	}
	if taskID := strings.TrimSpace(e.TaskID); taskID != "" {
		return TaskStage(e.Character, e.Platform, action, taskID, e.OccurredAt)
	}
	return Stage(e.Character, e.Platform, action, "", e.OccurredAt)
}

// TaskRef renders a task identifier as Telegram inline code markup so the
// identifier is visually distinct and can be copied with one tap. The Telegram
// client converts the tags into MessageEntityCode entities before sending.
func TaskRef(taskID string) string {
	taskID = strings.TrimSpace(taskID)
	if taskID == "" {
		return ""
	}
	return "任务编号：<code>" + taskID + "</code>"
}

// TaskStage renders the canonical task status card heading:
//
//	#人物 #平台
//	任务编号：<code>ID</code>
//	<emoji> HH:mm:ss JST 动作
//
// Keeping the task reference on its own line makes it easy for the Telegram
// client to merge multiple stages into one cumulative timeline message.
func TaskStage(person, site, action, taskID string, at time.Time) string {
	head := stageHeader(person, site)
	line := stageLine(action, at)
	if ref := TaskRef(taskID); ref != "" {
		return fmt.Sprintf("%s\n%s\n%s", head, ref, line)
	}
	return head + "\n" + line
}

// Stage renders the compact three-line notice with visual emoji badges:
//
//	#人物 #平台
//	<emoji> HH:mm:ss JST 动作
//	任务/来源标识
func Stage(person, site, action, reference string, at time.Time) string {
	head := stageHeader(person, site)
	line := stageLine(action, at)
	if reference = strings.TrimSpace(reference); reference != "" {
		return fmt.Sprintf("%s\n%s\n%s", head, line, reference)
	}
	return head + "\n" + line
}

func stageHeader(person, site string) string {
	var tags []string
	if tag := hashtag(person); tag != "" {
		tags = append(tags, "#"+tag)
	}
	if tag := hashtag(platformBadge(strings.TrimPrefix(strings.TrimSpace(site), "#"))); tag != "" {
		tags = append(tags, "#"+tag)
	}
	if len(tags) == 0 {
		tags = append(tags, "#任务")
	}
	return strings.Join(tags, " ")
}

func stageLine(action string, at time.Time) string {
	trimmedAction := strings.TrimSpace(action)
	icon := stageEmoji(trimmedAction)
	line := at.In(jstZone).Format("15:04:05") + " JST " + trimmedAction
	if icon != "" {
		line = icon + " " + line
	}
	return line
}

// PlatformName normalizes site/host values into the display label used in
// tags and notices (for example www.tiktok.com -> TikTok).
func PlatformName(site string) string {
	site = strings.TrimSpace(site)
	if site == "" {
		return ""
	}
	normalized := strings.ToLower(site)
	normalized = strings.TrimPrefix(normalized, "www.")
	normalized = strings.TrimSuffix(normalized, ".com")
	switch normalized {
	case "tiktok", "vt.tiktok", "vm.tiktok", "m.tiktok", "tiktoklive":
		return "TikTok"
	case "instagram", "ins", "ig", "l.instagram", "instagramlive", "inslive":
		return "INS"
	case "x", "twitter", "mobile.twitter":
		return "X"
	case "youtube", "yt", "youtu.be", "m.youtube", "music.youtube", "youtubelive":
		return "YouTube"
	case "joylink":
		return "joylink"
	case "melink":
		return "melink"
	default:
		return site
	}
}

func platformBadge(site string) string {
	return PlatformName(site)
}

func stageEmoji(action string) string {
	switch {
	case strings.Contains(action, "重试"):
		return "🔁"
	case strings.Contains(action, "失败"):
		return "❌"
	case strings.Contains(action, "待确认"), strings.Contains(action, "不确定"), strings.Contains(action, "限流"), strings.Contains(action, "风控"):
		return "⚠️"
	case strings.Contains(action, "完成"), strings.Contains(action, "已投递"), strings.Contains(action, "成功"):
		return "✅"
	case strings.Contains(action, "上传"), strings.Contains(action, "转发"):
		return "⬆️"
	case strings.Contains(action, "下载"), strings.Contains(action, "抓取"):
		return "⬇️"
	case strings.Contains(action, "入队"), strings.Contains(action, "排队"), strings.Contains(action, "等待"):
		return "⏳"
	default:
		return "ℹ️"
	}
}

func hashtag(value string) string {
	value = strings.TrimSpace(value)
	if value == "" {
		return ""
	}
	if fields := strings.Fields(value); len(fields) > 0 {
		value = fields[0]
	}
	value = strings.TrimPrefix(value, "#")
	value = strings.ReplaceAll(value, " ", "")
	if value == "" {
		return "任务"
	}
	var b strings.Builder
	lastUnderscore := false
	for _, r := range value {
		switch {
		case unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_':
			b.WriteRune(r)
			lastUnderscore = false
		case !lastUnderscore:
			b.WriteByte('_')
			lastUnderscore = true
		}
	}
	value = b.String()
	if strings.Trim(value, "_") == "" {
		return "任务"
	}
	return value
}

func concise(value string) string {
	value = strings.Join(strings.Fields(value), " ")
	if len(value) > 120 {
		return value[:120]
	}
	return value
}
