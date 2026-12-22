package delivery

import (
	"encoding/json"
	"errors"
	"math"
	"os"
	"regexp"
	"strings"
	"time"

	"gotobot/internal/media"
	"gotobot/internal/store/state"
)

// Only biliup's explicit terminal preupload rejection is evidence that a
// submission did not happen. A generic 601, timeout or lost receipt is not.
// v1.3.6 crates/biliup/src/uploader/line.rs and src/error.rs.
var biliPreuploadLimit = regexp.MustCompile(`(?m)^\s*Error: (?:upload rate limit \(code: 601\):[^\r\n]*|RateLimit \{ code: 601, message: [^\r\n]*\})\s*$`)
var biliSubmitRateLimit = regexp.MustCompile(`ResponseData\s*\{\s*code:\s*21566,\s*data:\s*None\b`)
var errBiliPreuploadLimit = errors.New("Bilibili preupload rejected with rate limit")

func provenBiliPreuploadLimit(output string) bool {
	output = strings.TrimSpace(biliLogColor.ReplaceAllString(output, ""))
	// Never interpret a command containing a success envelope as safe to replay.
	if strings.Contains(output, "bvid") || strings.Contains(output, "ResponseData { code: 0") {
		return false
	}
	if match := biliPreuploadLimit.FindStringIndex(output); match != nil && match[1] == len(output) {
		return true
	}
	return biliSubmitRateLimit.MatchString(output)
}

// BilibiliCooldownError is returned only before any publication attempt, or
// after a positively identified single-file preupload rejection.
type BilibiliCooldownError struct{ Until time.Time }

func (e *BilibiliCooldownError) Error() string {
	return "Bilibili upload deferred until " + e.Until.UTC().Format(time.RFC3339)
}

// Preserve compatibility with the legacy recorder's private cooldown state.
type biliCooldownState struct {
	Until float64 `json:"until"`
	Level int     `json:"level"`
	Last  float64 `json:"last"`
}

func (u *BiliupUploader) loadCooldown() error {
	if u.CooldownStatePath == "" {
		return nil
	}
	raw, err := media.ReadBoundedFile(u.CooldownStatePath, 4096)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	var next biliCooldownState
	if err != nil || json.Unmarshal(raw, &next) != nil || next.Level < 0 || next.Level > 1000000 || next.Last < 0 || next.Until < 0 || next.Until > 253402300799 || next.Last > 253402300799 {
		return errors.New("Bilibili cooldown state unavailable or invalid; upload stopped")
	}
	// Do not discard an in-memory pause if an earlier persistence attempt failed.
	if next.Until >= u.cooldown.Until {
		u.cooldown = next
	}
	return nil
}

func (u *BiliupUploader) saveCooldown() error {
	if u.CooldownStatePath == "" {
		return nil
	}
	raw, err := json.Marshal(u.cooldown)
	if err == nil {
		err = state.AtomicWritePrivateFile(u.CooldownStatePath, raw)
	}
	if err != nil {
		return errors.New("Bilibili cooldown state could not be saved")
	}
	return nil
}

func (u *BiliupUploader) startCooldown(now time.Time) (time.Time, error) {
	delays := [...]time.Duration{30 * time.Minute, time.Hour, 2 * time.Hour, 4 * time.Hour, 6 * time.Hour}
	level := u.cooldown.Level
	if float64(now.Unix())-u.cooldown.Last >= 86400 {
		level = 0
	}
	level = min(level, len(delays)-1)
	until := now.Add(delays[level]).UTC()
	u.cooldown = biliCooldownState{Until: float64(until.Unix()), Last: float64(now.Unix()), Level: level + 1}
	return until, u.saveCooldown()
}

func (u *BiliupUploader) cooldownUntil() time.Time {
	return time.Unix(int64(math.Ceil(u.cooldown.Until)), 0).UTC()
}
