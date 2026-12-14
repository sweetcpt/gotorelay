package media

import (
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// The legacy Showroom recorder used Japanese local time, independently of
// the server timezone. Keep the timestamp in the artifact name so recovery
// and delayed uploads never rename the recording to the upload date.
var showroomJST = time.FixedZone("JST", 9*60*60)
var showroomRoomKey = regexp.MustCompile(`^[A-Za-z0-9_-]{1,200}$`)

func ShowroomRecordingStem(account string, at time.Time) string {
	if !showroomRoomKey.MatchString(account) {
		account = "recording"
	}
	return account + "_" + at.In(showroomJST).Format("20060102_150405")
}

func ShowroomRecordingTime(path string) (time.Time, bool) {
	stem := strings.TrimSuffix(filepath.Base(path), filepath.Ext(path))
	const layout = "20060102_150405"
	if len(stem) <= len(layout) || stem[len(stem)-len(layout)-1] != '_' {
		return time.Time{}, false
	}
	if !showroomRoomKey.MatchString(stem[:len(stem)-len(layout)-1]) {
		return time.Time{}, false
	}
	at, err := time.ParseInLocation(layout, stem[len(stem)-len(layout):], showroomJST)
	return at, err == nil
}
