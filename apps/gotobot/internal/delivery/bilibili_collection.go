package delivery

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"gotobot/internal/media"
	"gotobot/internal/scheduler/tasks"
)

const (
	defaultBiliViewURL        = "https://api.bilibili.com/x/web-interface/view"
	defaultBiliSeasonsURL     = "https://member.bilibili.com/x2/creative/web/seasons"
	defaultBiliSectionURL     = "https://member.bilibili.com/x2/creative/web/season/section"
	defaultBiliAddEpisodesURL = "https://member.bilibili.com/x2/creative/web/season/section/episodes/add"
	defaultBiliCollectionUA   = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/132.0.0.0 Safari/537.36"
)

// CollectionResult represents the outcome of adding an already-uploaded
// Bilibili submission to a collection/season.
type CollectionResult struct {
	Status string // ADDED, EXISTS, RETRY, LOGIN_INVALID
	Error  string
}

// BilibiliCollectionClient implements Bilibili's member season/section REST
// workflow (view -> list_seasons -> pre-check -> add -> post-check) using the
// account's biliup login JSON cookies.
type BilibiliCollectionClient struct {
	HTTPClient     *http.Client
	UserAgent      string
	ViewURL        string
	SeasonsURL     string
	SectionURL     string
	AddEpisodesURL string
}

func NewBilibiliCollectionClient(httpClient *http.Client) *BilibiliCollectionClient {
	if httpClient == nil {
		httpClient = &http.Client{Timeout: 15 * time.Second}
	}
	return &BilibiliCollectionClient{
		HTTPClient:     httpClient,
		UserAgent:      defaultBiliCollectionUA,
		ViewURL:        defaultBiliViewURL,
		SeasonsURL:     defaultBiliSeasonsURL,
		SectionURL:     defaultBiliSectionURL,
		AddEpisodesURL: defaultBiliAddEpisodesURL,
	}
}

type biliCookieJar struct {
	CookieHeader string
	CSRF         string
	DedeUserID   string
}

func loadBilibiliCookiesFromLoginFile(path string) (biliCookieJar, error) {
	raw, err := media.ReadBoundedFile(path, 1024*1024)
	if err != nil {
		return biliCookieJar{}, errors.New("biliup login JSON unavailable")
	}
	var login struct {
		CookieInfo struct {
			Cookies []struct {
				Name  string `json:"name"`
				Value string `json:"value"`
			} `json:"cookies"`
		} `json:"cookie_info"`
	}
	if err := json.Unmarshal(raw, &login); err != nil {
		return biliCookieJar{}, errors.New("invalid biliup login JSON")
	}
	var pairs []string
	var jar biliCookieJar
	for _, c := range login.CookieInfo.Cookies {
		name := strings.TrimSpace(c.Name)
		val := strings.TrimSpace(c.Value)
		if name == "" {
			continue
		}
		pairs = append(pairs, name+"="+val)
		if name == "bili_jct" {
			jar.CSRF = val
		} else if name == "DedeUserID" {
			jar.DedeUserID = val
		}
	}
	if len(pairs) == 0 || jar.CSRF == "" {
		return biliCookieJar{}, errors.New("biliup login JSON missing cookies or bili_jct")
	}
	jar.CookieHeader = strings.Join(pairs, "; ")
	return jar, nil
}

// AddToSeason adds externalID (BVID or "av<aid>") to seasonID using the
// authenticated accountConfig login JSON.
func (c *BilibiliCollectionClient) AddToSeason(ctx context.Context, accountConfig, externalID, seasonID string) CollectionResult {
	seasonID = strings.TrimSpace(seasonID)
	externalID = strings.TrimSpace(externalID)
	if seasonID == "" || externalID == "" {
		return CollectionResult{Status: "RETRY", Error: "season_id and external_id are required"}
	}
	jar, err := loadBilibiliCookiesFromLoginFile(accountConfig)
	if err != nil {
		return CollectionResult{Status: "LOGIN_INVALID", Error: err.Error()}
	}

	aid, cid, title, res := c.fetchVideoInfo(ctx, jar, externalID)
	if res.Status != "" {
		return res
	}

	sectionID, res := c.findFirstSectionID(ctx, jar, seasonID)
	if res.Status != "" {
		return res
	}

	exists, res := c.sectionHasAID(ctx, jar, sectionID, aid)
	if res.Status != "" {
		return res
	}
	if exists {
		return CollectionResult{Status: "EXISTS"}
	}

	if res := c.postAddEpisode(ctx, jar, sectionID, aid, cid, title); res.Status != "" {
		return res
	}

	confirmed, res := c.sectionHasAID(ctx, jar, sectionID, aid)
	if res.Status != "" {
		return res
	}
	if !confirmed {
		return CollectionResult{Status: "RETRY", Error: "post-add verification failed"}
	}
	return CollectionResult{Status: "ADDED"}
}

func (c *BilibiliCollectionClient) fetchVideoInfo(ctx context.Context, jar biliCookieJar, externalID string) (int64, int64, string, CollectionResult) {
	params := url.Values{}
	if tasks.ValidBVID(externalID) {
		params.Set("bvid", externalID)
	} else {
		aidStr := strings.TrimPrefix(strings.ToLower(externalID), "av")
		if _, err := strconv.ParseInt(aidStr, 10, 64); err != nil {
			return 0, 0, "", CollectionResult{Status: "RETRY", Error: "invalid Bilibili external_id"}
		}
		params.Set("aid", aidStr)
	}
	body, err := c.doJSON(ctx, http.MethodGet, c.ViewURL+"?"+params.Encode(), jar, nil)
	if err != nil {
		return 0, 0, "", CollectionResult{Status: "RETRY", Error: err.Error()}
	}
	var resp struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
		Data    struct {
			AID   int64  `json:"aid"`
			CID   int64  `json:"cid"`
			Title string `json:"title"`
			Owner struct {
				Mid int64 `json:"mid"`
			} `json:"owner"`
			Pages []struct {
				CID int64 `json:"cid"`
			} `json:"pages"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &resp); err != nil {
		return 0, 0, "", CollectionResult{Status: "RETRY", Error: "decode Bilibili view response"}
	}
	if resp.Code == -404 {
		return 0, 0, "", CollectionResult{Status: "RETRY", Error: "video not queryable yet"}
	}
	if resp.Code != 0 {
		return 0, 0, "", classifyBiliAPIError(resp.Code, resp.Message)
	}
	if jar.DedeUserID != "" && resp.Data.Owner.Mid > 0 && strconv.FormatInt(resp.Data.Owner.Mid, 10) != jar.DedeUserID {
		return 0, 0, "", CollectionResult{Status: "RETRY", Error: "video owner mid does not match authenticated account"}
	}
	cid := resp.Data.CID
	if cid == 0 && len(resp.Data.Pages) > 0 {
		cid = resp.Data.Pages[0].CID
	}
	if resp.Data.AID == 0 || cid == 0 {
		return 0, 0, "", CollectionResult{Status: "RETRY", Error: "aid or cid unavailable"}
	}
	return resp.Data.AID, cid, resp.Data.Title, CollectionResult{}
}

func (c *BilibiliCollectionClient) findFirstSectionID(ctx context.Context, jar biliCookieJar, seasonID string) (int64, CollectionResult) {
	const pageSize = 30
	totalPages := 1
	for pn := 1; pn <= totalPages; pn++ {
		params := url.Values{
			"pn":    {strconv.Itoa(pn)},
			"ps":    {strconv.Itoa(pageSize)},
			"order": {"mtime"},
			"sort":  {"desc"},
			"draft": {"1"},
		}
		body, err := c.doJSON(ctx, http.MethodGet, c.SeasonsURL+"?"+params.Encode(), jar, nil)
		if err != nil {
			return 0, CollectionResult{Status: "RETRY", Error: err.Error()}
		}
		var resp struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
			Data    struct {
				Page struct {
					Total int `json:"total"`
				} `json:"page"`
				Seasons []struct {
					Season struct {
						ID int64 `json:"id"`
					} `json:"season"`
					Sections struct {
						Sections []struct {
							ID int64 `json:"id"`
						} `json:"sections"`
					} `json:"sections"`
				} `json:"seasons"`
			} `json:"data"`
		}
		if err := json.Unmarshal(body, &resp); err != nil {
			return 0, CollectionResult{Status: "RETRY", Error: "decode Bilibili seasons response"}
		}
		if resp.Code != 0 {
			return 0, classifyBiliAPIError(resp.Code, resp.Message)
		}
		if pn == 1 && resp.Data.Page.Total > totalPages {
			totalPages = resp.Data.Page.Total
		}
		for _, item := range resp.Data.Seasons {
			if strconv.FormatInt(item.Season.ID, 10) == seasonID {
				if len(item.Sections.Sections) > 0 && item.Sections.Sections[0].ID > 0 {
					return item.Sections.Sections[0].ID, CollectionResult{}
				}
				return 0, CollectionResult{Status: "RETRY", Error: "season has no sections"}
			}
		}
	}
	return 0, CollectionResult{Status: "RETRY", Error: "season not found on authenticated account"}
}

func (c *BilibiliCollectionClient) sectionHasAID(ctx context.Context, jar biliCookieJar, sectionID, aid int64) (bool, CollectionResult) {
	params := url.Values{"id": {strconv.FormatInt(sectionID, 10)}}
	body, err := c.doJSON(ctx, http.MethodGet, c.SectionURL+"?"+params.Encode(), jar, nil)
	if err != nil {
		return false, CollectionResult{Status: "RETRY", Error: err.Error()}
	}
	var resp struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
		Data    struct {
			Episodes []struct {
				AID int64 `json:"aid"`
			} `json:"episodes"`
			Archives []struct {
				AID int64 `json:"aid"`
			} `json:"archives"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &resp); err != nil {
		return false, CollectionResult{Status: "RETRY", Error: "decode Bilibili section response"}
	}
	if resp.Code != 0 {
		return false, classifyBiliAPIError(resp.Code, resp.Message)
	}
	for _, ep := range resp.Data.Episodes {
		if ep.AID == aid {
			return true, CollectionResult{}
		}
	}
	for _, ar := range resp.Data.Archives {
		if ar.AID == aid {
			return true, CollectionResult{}
		}
	}
	return false, CollectionResult{}
}

func (c *BilibiliCollectionClient) postAddEpisode(ctx context.Context, jar biliCookieJar, sectionID, aid, cid int64, title string) CollectionResult {
	payload := map[string]any{
		"sectionId": sectionID,
		"episodes": []map[string]any{{
			"aid":          aid,
			"cid":          cid,
			"title":        title,
			"charging_pay": 0,
		}},
		"csrf": jar.CSRF,
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return CollectionResult{Status: "RETRY", Error: "encode add episode payload"}
	}
	params := url.Values{"csrf": {jar.CSRF}}
	body, err := c.doJSON(ctx, http.MethodPost, c.AddEpisodesURL+"?"+params.Encode(), jar, raw)
	if err != nil {
		return CollectionResult{Status: "RETRY", Error: err.Error()}
	}
	var resp struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	}
	if err := json.Unmarshal(body, &resp); err != nil {
		return CollectionResult{Status: "RETRY", Error: "decode add episode response"}
	}
	if resp.Code != 0 {
		return classifyBiliAPIError(resp.Code, resp.Message)
	}
	return CollectionResult{}
}

func (c *BilibiliCollectionClient) doJSON(ctx context.Context, method, targetURL string, jar biliCookieJar, body []byte) ([]byte, error) {
	var bodyReader io.Reader
	if body != nil {
		bodyReader = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, targetURL, bodyReader)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", c.UserAgent)
	req.Header.Set("Cookie", jar.CookieHeader)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	client := c.HTTPClient
	if client == nil {
		client = &http.Client{Timeout: 15 * time.Second}
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("bilibili API HTTP %d", resp.StatusCode)
	}
	const maxResponseBytes = 4 * 1024 * 1024
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxResponseBytes {
		return nil, errors.New("bilibili API response exceeds size limit")
	}
	return data, nil
}

func classifyBiliAPIError(code int, message string) CollectionResult {
	lower := strings.ToLower(message)
	if code == -101 || code == -400 ||
		strings.Contains(lower, "login") || strings.Contains(lower, "登录") ||
		strings.Contains(lower, "cookie") || strings.Contains(lower, "csrf") {
		return CollectionResult{Status: "LOGIN_INVALID", Error: message}
	}
	if message == "" {
		message = fmt.Sprintf("bilibili API error %d", code)
	}
	return CollectionResult{Status: "RETRY", Error: message}
}
