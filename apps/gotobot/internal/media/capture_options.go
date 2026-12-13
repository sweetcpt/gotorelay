package media

import (
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

// CaptureOptions contains references to protected profiles, never raw cookies.
type CaptureOptions struct {
	RemuxToMP4                                                bool
	FFmpegPath                                                string
	DeleteAfterDelivery                                       bool
	Quality, ProfileDir, AuthProfile, NiconicoTimeshiftOffset string
	RetryStreamsSeconds, RetryOpenAttempts                    int
}

var profileName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,95}$`)

func ValidNiconicoTimeshiftOffset(value string) bool {
	value = strings.TrimSpace(value)
	if value == "" {
		return true
	}
	if regexp.MustCompile(`^[0-9]{1,8}$`).MatchString(value) {
		return true
	}
	if regexp.MustCompile(`^(?:[0-9]{1,4}:)?[0-5]?[0-9]:[0-5][0-9]$`).MatchString(value) {
		return true
	}
	return regexp.MustCompile(`^(?:(?:[0-9]+)h)?(?:(?:[0-9]+)m)?(?:(?:[0-9]+)s)?$`).MatchString(value) && strings.IndexAny(value, "hms") >= 0
}

func (q StreamlinkRequest) captureArgs() ([]string, error) {
	o := q.Options
	quality := strings.TrimSpace(o.Quality)
	if quality == "" {
		quality = "best"
	}
	if strings.HasPrefix(quality, "-") || strings.ContainsAny(quality, "\r\n\x00") || len(quality) > 128 {
		return nil, errors.New("invalid stream quality")
	}
	args := []string{"--no-config"}
	if o.AuthProfile != "" {
		if !profileName.MatchString(o.AuthProfile) || !filepath.IsAbs(o.ProfileDir) {
			return nil, errors.New("invalid recording profile reference")
		}
		path := filepath.Join(o.ProfileDir, o.AuthProfile+".conf")
		info, err := os.Lstat(path)
		if err != nil || !info.Mode().IsRegular() {
			return nil, errors.New("recording profile unavailable")
		}
		args = []string{"--config", path}
	}
	if o.RetryStreamsSeconds != 0 || o.RetryOpenAttempts != 0 {
		if o.RetryStreamsSeconds < 1 || o.RetryStreamsSeconds > 3600 || o.RetryOpenAttempts < 1 || o.RetryOpenAttempts > 100 {
			return nil, errors.New("invalid recording retry limits")
		}
		args = append(args, "--retry-streams", strconv.Itoa(o.RetryStreamsSeconds), "--retry-max", "0", "--retry-open", strconv.Itoa(o.RetryOpenAttempts))
	}
	if off := o.NiconicoTimeshiftOffset; off != "" {
		u, err := url.Parse(q.URL)
		if err != nil || off != strings.TrimSpace(off) || !ValidNiconicoTimeshiftOffset(off) {
			return nil, errors.New("invalid recording offset")
		}
		host := strings.ToLower(u.Hostname())
		if host == "nicovideo.jp" || strings.HasSuffix(host, ".nicovideo.jp") {
			args = append(args, "--niconico-timeshift-offset", off)
		}
	}
	return append(args, strings.TrimSpace(q.URL), quality), nil
}
