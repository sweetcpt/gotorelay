package instagram

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
)

const (
	profilePostsDocID        = "29483846714553007"
	profilePostsFriendlyName = "PolarisLoggedOutDesktopWWWProfilePostsTabContentQuery"
	graphqlEndpoint          = "https://www.instagram.com/api/graphql"
	instagramAppID           = "936619743392459"
)

var lsdTokenRe = regexp.MustCompile(`"LSD",\[\],\{"token":"([^"]+)"\}`)

// ResolveShareURL expands an instagram.com/share/... short URL to its canonical target URL.
func ResolveShareURL(ctx context.Context, rawURL, proxy string) (string, error) {
	for _, att := range proxyAttempts(proxy) {
		client, err := newHTTPClient(att.proxy, 20*time.Second, false)
		if err != nil {
			continue
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
		if err != nil {
			continue
		}
		applyDefaultHeaders(req)
		resp, err := client.Do(req)
		if err != nil {
			continue
		}
		finalURL := rawURL
		if resp.Request != nil && resp.Request.URL != nil {
			finalURL = resp.Request.URL.String()
		}
		_ = resp.Body.Close()
		if finalURL != "" && finalURL != rawURL {
			return finalURL, nil
		}
	}
	return rawURL, nil
}

func randomLSD() string {
	buf := make([]byte, 8)
	_, _ = rand.Read(buf)
	return hex.EncodeToString(buf)
}

func fetchLSDToken(ctx context.Context, client *http.Client, username string) string {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, fmt.Sprintf("https://www.instagram.com/%s/", url.PathEscape(username)), nil)
	if err != nil {
		return randomLSD()
	}
	applyDefaultHeaders(req)
	resp, err := client.Do(req)
	if err != nil {
		return randomLSD()
	}
	body, _ := readBounded(resp.Body)
	_ = resp.Body.Close()
	if m := lsdTokenRe.FindStringSubmatch(string(body)); len(m) >= 2 && m[1] != "" {
		return m[1]
	}
	return randomLSD()
}

// EnumerateProfilePosts fetches recent public posts and reels for a username
// using Instagram's logged-out GraphQL endpoint (no cookies required).
func EnumerateProfilePosts(ctx context.Context, username string, limit int, proxy string) ([]PostSummary, error) {
	username = strings.TrimPrefix(strings.TrimSpace(username), "@")
	if username == "" {
		return nil, errors.New("instagram username is required")
	}
	if limit <= 0 {
		limit = 12
	}
	if limit > 50 {
		limit = 50
	}

	var errs []string
	for _, att := range proxyAttempts(proxy) {
		client, err := newHTTPClient(att.proxy, 30*time.Second, true)
		if err != nil {
			errs = append(errs, err.Error())
			continue
		}
		lsd := fetchLSDToken(ctx, client, username)
		varsJSON, _ := json.Marshal(map[string]any{
			"data": map[string]any{
				"count": limit,
			},
			"username": username,
			"__relay_internal__pv__PolarisIsLoggedInrelayprovider": false,
		})
		form := url.Values{
			"lsd":                      {lsd},
			"fb_api_caller_class":      {"RelayModern"},
			"fb_api_req_friendly_name": {profilePostsFriendlyName},
			"variables":                {string(varsJSON)},
			"doc_id":                   {profilePostsDocID},
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, graphqlEndpoint, strings.NewReader(form.Encode()))
		if err != nil {
			errs = append(errs, err.Error())
			continue
		}
		applyDefaultHeaders(req)
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("X-IG-App-ID", instagramAppID)
		req.Header.Set("X-FB-LSD", lsd)
		req.Header.Set("X-FB-Friendly-Name", profilePostsFriendlyName)
		req.Header.Set("Origin", "https://www.instagram.com")
		req.Header.Set("Referer", fmt.Sprintf("https://www.instagram.com/%s/", url.PathEscape(username)))

		resp, err := client.Do(req)
		if err != nil {
			errs = append(errs, fmt.Sprintf("%s: graphql: %v", att.mode, err))
			continue
		}
		body, readErr := readBounded(resp.Body)
		_ = resp.Body.Close()
		if readErr != nil || resp.StatusCode < 200 || resp.StatusCode >= 300 {
			errs = append(errs, fmt.Sprintf("%s: graphql HTTP %d", att.mode, resp.StatusCode))
			continue
		}
		posts, err := parseProfileGraphQLPosts(body, limit)
		if err != nil {
			errs = append(errs, fmt.Sprintf("%s: %v", att.mode, err))
			continue
		}
		return posts, nil
	}
	return nil, fmt.Errorf("instagram logged-out profile enumeration failed: %s", strings.Join(errs, "; "))
}

func parseProfileGraphQLPosts(raw []byte, limit int) ([]PostSummary, error) {
	var envelope struct {
		Data struct {
			Connection struct {
				Edges []struct {
					Node struct {
						Code        string `json:"code"`
						MediaType   int    `json:"media_type"`
						ProductType string `json:"product_type"`
						TakenAt     int64  `json:"taken_at"`
						Caption     *struct {
							Text string `json:"text"`
						} `json:"caption"`
					} `json:"node"`
				} `json:"edges"`
			} `json:"xdt_api__v1__feed__user_timeline_graphql_connection"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &envelope); err != nil {
		return nil, fmt.Errorf("parse graphql response: %w", err)
	}
	edges := envelope.Data.Connection.Edges
	if len(edges) == 0 {
		return nil, errors.New("graphql returned no profile edges")
	}
	out := make([]PostSummary, 0, min(len(edges), limit))
	seen := make(map[string]bool, len(edges))
	for _, e := range edges {
		code := strings.TrimSpace(e.Node.Code)
		if code == "" || seen[code] {
			continue
		}
		seen[code] = true
		isVideo := e.Node.MediaType == 2 || e.Node.ProductType == "clips" || e.Node.ProductType == "igtv"
		kindPath := "p"
		if isVideo {
			kindPath = "reel"
		}
		caption := ""
		if e.Node.Caption != nil {
			caption = strings.TrimSpace(e.Node.Caption.Text)
		}
		out = append(out, PostSummary{
			Code:    code,
			URL:     fmt.Sprintf("https://www.instagram.com/%s/%s/", kindPath, code),
			TakenAt: e.Node.TakenAt,
			Caption: caption,
			IsVideo: isVideo,
		})
		if len(out) >= limit {
			break
		}
	}
	return out, nil
}
