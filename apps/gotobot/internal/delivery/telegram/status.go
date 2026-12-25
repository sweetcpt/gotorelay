package telegram

import (
	"context"
	"log"
	"strings"
	"time"

	"github.com/gotd/td/telegram/message/entity"
	"github.com/gotd/td/telegram/message/styling"
	"github.com/gotd/td/tg"
)

type streamMsgState struct {
	msgID       int
	lastEditAt  time.Time
	lastText    string
	pendingText string
}

// progressTransport is the small transport surface needed by the streaming
// status timeline. It keeps the edit/send orchestration independently testable
// without a live Telegram session.
type progressTransport interface {
	editProgressMessage(ctx context.Context, msgID int, text string) (notModified bool, err error)
	sendProgressMessage(ctx context.Context, text string) (msgID int, err error)
}

func streamProgressKey(text string) string {
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		prefix := ""
		switch {
		case strings.HasPrefix(line, "任务编号："):
			prefix = "任务编号："
		case strings.HasPrefix(line, "任务编号:"):
			prefix = "任务编号:"
		default:
			continue
		}
		key := strings.TrimSpace(strings.TrimPrefix(line, prefix))
		key = strings.TrimPrefix(key, "<code>")
		key = strings.TrimSuffix(key, "</code>")
		return strings.TrimSpace(key)
	}
	return ""
}

func progressStageAction(line string) string {
	trimmed := strings.TrimSpace(line)
	if index := strings.Index(trimmed, " JST "); index >= 0 {
		return strings.TrimSpace(trimmed[index+len(" JST "):])
	}
	return trimmed
}

func progressStageRank(line string) int {
	action := progressStageAction(line)
	switch {
	case strings.Contains(action, "入队"):
		return 10
	case strings.HasPrefix(action, "开始下载"):
		return 20
	case strings.HasPrefix(action, "下载进度"):
		return 25
	case strings.Contains(action, "重试"):
		return 26
	case strings.HasPrefix(action, "下载完成"):
		return 30
	case strings.Contains(action, "重封装"):
		return 35
	case strings.HasPrefix(action, "开始转发") || strings.HasPrefix(action, "开始上传"):
		return 40
	case strings.HasPrefix(action, "上传进度"):
		return 45
	default:
		return 50
	}
}

func progressStageKey(line string) string {
	action := progressStageAction(line)
	switch {
	case strings.HasPrefix(action, "下载进度"):
		return "下载进度"
	case strings.Contains(action, "重试"):
		return "下载重试"
	case strings.HasPrefix(action, "重封装进度"):
		return "重封装进度"
	case strings.HasPrefix(action, "上传进度"):
		return "上传进度"
	case strings.HasPrefix(action, "正在处理第"):
		return "正在处理第"
	case strings.HasPrefix(action, "正在上传分片"):
		return "正在上传分片"
	}
	if index := strings.IndexAny(action, "：:"); index > 0 {
		return strings.TrimSpace(action[:index])
	}
	return action
}

// isTerminalProgressText only reports true for the final task outcome. A
// successful download is an intermediate stage: the task still has to be
// forwarded, so clearing the tracked message there would force a new message.
func isTerminalProgressText(text string) bool {
	doc := parseProgressDocument(text)
	if len(doc.stages) == 0 {
		return false
	}
	action := progressStageAction(doc.stages[len(doc.stages)-1])
	if strings.Contains(action, "重试") {
		return false
	}
	for _, marker := range []string{
		"转发完成", "转发失败", "转发结果待确认", "转发待确认", "待确认",
		"任务完成", "任务失败", "任务已取消", "下载失败", "上传失败",
	} {
		if strings.Contains(action, marker) {
			return true
		}
	}
	return false
}

type progressDocument struct {
	header string
	ref    string
	stages []string
}

func parseProgressDocument(text string) progressDocument {
	var doc progressDocument
	text = strings.ReplaceAll(text, "\r\n", "\n")
	for _, raw := range strings.Split(strings.TrimSpace(text), "\n") {
		line := strings.TrimSpace(raw)
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "任务编号：") || strings.HasPrefix(line, "任务编号:") {
			if doc.ref == "" {
				doc.ref = line
				continue
			}
		}
		if doc.header == "" && strings.HasPrefix(line, "#") {
			doc.header = line
			continue
		}
		doc.stages = append(doc.stages, line)
	}
	return doc
}

func formatProgressDocument(doc progressDocument) string {
	lines := make([]string, 0, len(doc.stages)+2)
	if doc.header != "" {
		lines = append(lines, doc.header)
	}
	if doc.ref != "" {
		lines = append(lines, doc.ref)
	}
	lines = append(lines, doc.stages...)
	return strings.Join(lines, "\n")
}

// mergeProgressText folds one stage update into the previous cumulative
// timeline. Repeated transient stages such as download progress or retries
// replace their own line instead of spamming the card.
func mergeProgressText(previous, next string) string {
	nextDoc := parseProgressDocument(next)
	if nextDoc.ref == "" && nextDoc.header == "" && len(nextDoc.stages) == 0 {
		return strings.TrimSpace(next)
	}
	if strings.TrimSpace(previous) == "" {
		return formatProgressDocument(nextDoc)
	}
	prevDoc := parseProgressDocument(previous)
	merged := prevDoc
	if nextDoc.header != "" {
		merged.header = nextDoc.header
	}
	if nextDoc.ref != "" {
		merged.ref = nextDoc.ref
	}
	for _, stage := range nextDoc.stages {
		key := progressStageKey(stage)
		replaced := false
		for index := range merged.stages {
			if progressStageKey(merged.stages[index]) == key {
				merged.stages[index] = stage
				replaced = true
				break
			}
		}
		if !replaced {
			insertAt := len(merged.stages)
			rank := progressStageRank(stage)
			for index, existing := range merged.stages {
				if progressStageRank(existing) > rank {
					insertAt = index
					break
				}
			}
			merged.stages = append(merged.stages, "")
			copy(merged.stages[insertAt+1:], merged.stages[insertAt:])
			merged.stages[insertAt] = stage
		}
	}
	return formatProgressDocument(merged)
}

// styledTextOptions parses the internal <code>...</code> markup into Telegram
// styled text options so identifiers render in monospace and can be copied by
// tapping them.
func styledTextOptions(text string) []styling.StyledTextOption {
	opts := make([]styling.StyledTextOption, 0, 4)
	rest := text
	for {
		start := strings.Index(rest, "<code>")
		if start < 0 {
			if rest != "" {
				opts = append(opts, styling.Plain(rest))
			}
			break
		}
		if start > 0 {
			opts = append(opts, styling.Plain(rest[:start]))
		}
		rest = rest[start+len("<code>"):]
		end := strings.Index(rest, "</code>")
		if end < 0 {
			opts = append(opts, styling.Plain("<code>"+rest))
			break
		}
		opts = append(opts, styling.Code(rest[:end]))
		rest = rest[end+len("</code>"):]
	}
	if len(opts) == 0 {
		opts = append(opts, styling.Plain(text))
	}
	return opts
}

func buildStyledContent(text string) (string, []tg.MessageEntityClass) {
	var builder entity.Builder
	if err := styling.Perform(&builder, styledTextOptions(text)...); err != nil {
		return text, nil
	}
	plain, entities := builder.Complete()
	return plain, entities
}

func stripCodeTags(text string) string {
	text = strings.ReplaceAll(text, "<code>", "")
	text = strings.ReplaceAll(text, "</code>", "")
	return text
}

func (c *Client) runProgress(ctx context.Context, transport progressTransport, mapKey, text string, now time.Time) error {
	c.streamMu.Lock()
	if c.streamMsgs == nil {
		c.streamMsgs = make(map[string]streamMsgState)
	}
	state, hasState := c.streamMsgs[mapKey]
	c.streamMu.Unlock()

	base := ""
	if hasState && state.msgID > 0 {
		base = state.pendingText
		if base == "" {
			base = state.lastText
		}
	}
	merged := mergeProgressText(base, text)
	terminal := isTerminalProgressText(merged)
	interval := c.progressEditInterval
	if interval <= 0 {
		interval = defaultProgressEditInterval
	}

	if hasState && state.msgID > 0 {
		if merged == state.lastText && state.pendingText == "" {
			if terminal {
				c.streamMu.Lock()
				delete(c.streamMsgs, mapKey)
				c.streamMu.Unlock()
			}
			return nil
		}
		if !terminal && now.Sub(state.lastEditAt) < interval {
			c.streamMu.Lock()
			state.pendingText = merged
			c.streamMsgs[mapKey] = state
			c.streamMu.Unlock()
			return nil
		}
		notModified, editErr := transport.editProgressMessage(ctx, state.msgID, merged)
		if editErr == nil || notModified {
			c.streamMu.Lock()
			if terminal {
				delete(c.streamMsgs, mapKey)
			} else {
				c.streamMsgs[mapKey] = streamMsgState{msgID: state.msgID, lastEditAt: now, lastText: merged}
			}
			c.streamMu.Unlock()
			return nil
		}
		// If the previous message was deleted or cannot be edited, fall through
		// to send a fresh one and record why instead of silently swallowing it.
		log.Printf("[Telegram] edit streaming status message failed (msg=%d): %v; sending a new message", state.msgID, editErr)
	}

	msgID, err := transport.sendProgressMessage(ctx, merged)
	if err != nil {
		return err
	}
	if msgID <= 0 {
		log.Printf("[Telegram] streaming status message has no message id (key=%s)", mapKey)
		return nil
	}
	c.streamMu.Lock()
	if terminal {
		delete(c.streamMsgs, mapKey)
	} else {
		c.streamMsgs[mapKey] = streamMsgState{msgID: msgID, lastEditAt: now, lastText: merged}
	}
	c.streamMu.Unlock()
	return nil
}
