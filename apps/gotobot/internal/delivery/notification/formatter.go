package notification

import (
	"time"

	"gotobot/internal/delivery/notifyfmt"
)

type EventType string

const (
	EventFetchStart         EventType = "fetch.start"
	EventFetchResult        EventType = "fetch.result"
	EventDownloadStart      EventType = "download.start"
	EventDownloadComplete   EventType = "download.complete"
	EventDownloadFailed     EventType = "download.failed"
	EventForwardStart       EventType = "forward.start"
	EventForwardComplete    EventType = "forward.complete"
	EventForwardFailed      EventType = "forward.failed"
	EventForwardUncertain   EventType = "forward.uncertain"
	EventRecordingStarted   EventType = "recording.started"
	EventRecordingCompleted EventType = "recording.completed"
)

// NotificationMessage is retained as a small compatibility wrapper; all
// presentation rules live in notifyfmt.
type NotificationMessage struct {
	Character string
	Source    string
	EventType EventType
	Timestamp time.Time
	Stage     string
	TaskID    string
}

func (m NotificationMessage) Format() string {
	at := m.Timestamp
	if at.IsZero() {
		at = time.Now()
	}
	ref := ""
	if m.TaskID != "" {
		ref = "任务编号：" + m.TaskID
	}
	return notifyfmt.Stage(m.Character, m.Source, m.Stage, ref, at)
}

func BuildNotificationMessage(character, source string, eventType EventType, stage, taskID string) NotificationMessage {
	return NotificationMessage{Character: character, Source: source, EventType: eventType, Timestamp: time.Now(), Stage: stage, TaskID: taskID}
}

func FormatEvent(character, source, stage, taskID string) string {
	return BuildNotificationMessage(character, source, "", stage, taskID).Format()
}
