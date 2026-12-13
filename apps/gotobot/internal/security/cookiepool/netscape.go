package cookiepool

import (
	"bufio"
	"fmt"
	"strconv"
	"strings"
)

// NetscapeCookie is one parsed Netscape-format cookie row. Values are secrets
// and must never be included in logs or API responses.
type NetscapeCookie struct {
	Domain            string
	IncludeSubdomains bool
	Path              string
	Secure            bool
	Expires           int64
	Name              string
	Value             string
	HTTPOnly          bool
}

// ParseNetscapeCookieFile validates and parses a Netscape cookies.txt file.
func ParseNetscapeCookieFile(raw []byte) ([]NetscapeCookie, error) {
	if len(raw) == 0 || len(raw) > 16*1024*1024 {
		return nil, fmt.Errorf("cookie file is empty or too large")
	}
	scanner := bufio.NewScanner(strings.NewReader(string(raw)))
	scanner.Buffer(make([]byte, 4096), 16*1024*1024)
	cookies := make([]NetscapeCookie, 0)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || (strings.HasPrefix(line, "#") && !strings.HasPrefix(strings.ToLower(line), "#httponly_")) {
			continue
		}
		fields := strings.Split(scanner.Text(), "\t")
		if len(fields) != 7 {
			return nil, fmt.Errorf("cookie file is not Netscape format")
		}
		cookie := NetscapeCookie{Domain: strings.TrimSpace(fields[0])}
		if strings.HasPrefix(strings.ToLower(cookie.Domain), "#httponly_") {
			cookie.HTTPOnly = true
			cookie.Domain = cookie.Domain[len("#HttpOnly_"):]
		}
		cookie.Domain = strings.TrimSpace(cookie.Domain)
		if cookie.Domain == "" || strings.ContainsAny(cookie.Domain, "\t /:@") {
			return nil, fmt.Errorf("cookie file contains an invalid domain")
		}
		includeSubdomains, err := parseNetscapeBool(fields[1])
		if err != nil {
			return nil, fmt.Errorf("cookie file contains an invalid domain flag")
		}
		cookie.IncludeSubdomains = includeSubdomains
		cookie.Path = strings.TrimSpace(fields[2])
		if !strings.HasPrefix(cookie.Path, "/") {
			return nil, fmt.Errorf("cookie file contains an invalid path")
		}
		cookie.Secure, err = parseNetscapeBool(fields[3])
		if err != nil {
			return nil, fmt.Errorf("cookie file contains an invalid secure flag")
		}
		cookie.Expires, err = strconv.ParseInt(strings.TrimSpace(fields[4]), 10, 64)
		if err != nil || cookie.Expires < 0 {
			return nil, fmt.Errorf("cookie file contains an invalid expiry")
		}
		cookie.Name = strings.TrimSpace(fields[5])
		cookie.Value = strings.TrimSpace(fields[6])
		if cookie.Name == "" || cookie.Value == "" {
			return nil, fmt.Errorf("cookie file contains an empty name or value")
		}
		cookies = append(cookies, cookie)
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("read cookie file: %w", err)
	}
	if len(cookies) == 0 {
		return nil, fmt.Errorf("cookie file contains no cookie entries")
	}
	return cookies, nil
}

func parseNetscapeBool(value string) (bool, error) {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "true":
		return true, nil
	case "false":
		return false, nil
	default:
		return false, fmt.Errorf("invalid boolean")
	}
}
