package delivery

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"gotobot/internal/scheduler/tasks"
)

func TestBiliupUploaderCollectionPreservesUploadReceiptOnSeasonFailure(t *testing.T) {
	dir := t.TempDir()
	mediaFile := filepath.Join(dir, "video.mp4")
	if err := os.WriteFile(mediaFile, []byte("mp4-content"), 0o644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	credDir := filepath.Join(dir, "creds")
	if err := os.MkdirAll(credDir, 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	if err := os.WriteFile(filepath.Join(credDir, "bili-main.json"), []byte(`{"token_info":{"access_token":"tok"}}`), 0o644); err != nil {
		t.Fatalf("WriteFile cred: %v", err)
	}

	uploader := NewBiliupUploader("biliup", credDir, 20)
	uploader.runUpload = func(_ context.Context, _ string, _ ...string) (string, error) {
		return `{"code":0,"data":{"bvid":"BV1xx411c7mD"}}`, nil
	}
	uploader.runShow = func(_ context.Context, _ string, _ ...string) (string, error) {
		return `{"archive":{"bvid":"BV1xx411c7mD","title":"【示例成员13】Test","state":0},"videos":[{"cid":1}]}`, nil
	}
	uploader.SeasonAdder = func(_ context.Context, _, externalID, seasonID string) (string, error) {
		if externalID != "BV1xx411c7mD" || seasonID != "9000011" {
			t.Fatalf("unexpected season add args: %s / %s", externalID, seasonID)
		}
		return "ADDED", nil
	}
	res, err := uploader.Upload(context.Background(), Request{
		Platform:  tasks.PlatformBilibili,
		AccountID: "bili-main",
		Files:     []string{mediaFile},
		Title:     "【示例成员13】Test",
		Tags:      []string{"示例成员13", "TikTok"},
		SeasonID:  "9000011",
	})
	if err != nil {
		t.Fatalf("Upload with season add: %v", err)
	}
	if res.ExternalID != "BV1xx411c7mD" || res.CollectionStatus != "ADDED" || res.CollectionError != "" {
		t.Fatalf("unexpected result: %#v", res)
	}

	// Collection failure must NOT fail upload or lose ExternalID.
	uploader.SeasonAdder = func(_ context.Context, _, _, _ string) (string, error) {
		return "", errors.New("season -404 index delay")
	}
	res2, err := uploader.Upload(context.Background(), Request{
		Platform:  tasks.PlatformBilibili,
		AccountID: "bili-main",
		Files:     []string{mediaFile},
		Title:     "【示例成员13】Test",
		SeasonID:  "9000011",
	})
	if err != nil {
		t.Fatalf("collection failure must not fail upload: %v", err)
	}
	if res2.ExternalID != "BV1xx411c7mD" || res2.CollectionStatus != "RETRY" || res2.CollectionError == "" {
		t.Fatalf("unexpected result on collection failure: %#v", res2)
	}
}

func TestBilibiliCollectionClientRESTWorkflow(t *testing.T) {
	dir := t.TempDir()
	loginFile := filepath.Join(dir, "bili-main.json")
	if err := os.WriteFile(loginFile, []byte(`{"cookie_info":{"cookies":[{"name":"SESSDATA","value":"s1"},{"name":"bili_jct","value":"csrf1"},{"name":"DedeUserID","value":"12345"}]}}`), 0o644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	var mode string
	var addedAID int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/view":
			if mode == "404" {
				_ = json.NewEncoder(w).Encode(map[string]any{"code": -404, "message": "not found"})
				return
			}
			if mode == "login_invalid" {
				_ = json.NewEncoder(w).Encode(map[string]any{"code": -101, "message": "账号未登录"})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 0,
				"data": map[string]any{"aid": 9901, "cid": 8801, "title": "TikTok Clip"},
			})
		case "/seasons":
			sid := int64(9000011)
			if mode == "wrong_owner" {
				sid = 9999999
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 0,
				"data": map[string]any{
					"page": map[string]any{"total": 1},
					"seasons": []map[string]any{{
						"season":   map[string]any{"id": sid},
						"sections": map[string]any{"sections": []map[string]any{{"id": 7001}}},
					}},
				},
			})
		case "/section":
			var eps []map[string]any
			if mode == "exists" || addedAID == 9901 {
				eps = append(eps, map[string]any{"aid": 9901})
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"episodes": eps}})
		case "/add":
			addedAID = 9901
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	client := &BilibiliCollectionClient{
		HTTPClient:     srv.Client(),
		UserAgent:      "test-ua",
		ViewURL:        srv.URL + "/view",
		SeasonsURL:     srv.URL + "/seasons",
		SectionURL:     srv.URL + "/section",
		AddEpisodesURL: srv.URL + "/add",
	}

	mode = "404"
	if res := client.AddToSeason(context.Background(), loginFile, "BV1xx411c7mD", "9000011"); res.Status != "RETRY" {
		t.Fatalf("expected RETRY on -404, got %#v", res)
	}
	mode = "login_invalid"
	if res := client.AddToSeason(context.Background(), loginFile, "BV1xx411c7mD", "9000011"); res.Status != "LOGIN_INVALID" {
		t.Fatalf("expected LOGIN_INVALID on -101, got %#v", res)
	}
	mode = "wrong_owner"
	if res := client.AddToSeason(context.Background(), loginFile, "BV1xx411c7mD", "9000011"); res.Status != "RETRY" {
		t.Fatalf("expected RETRY on season ownership mismatch, got %#v", res)
	}
	mode = "exists"
	if res := client.AddToSeason(context.Background(), loginFile, "BV1xx411c7mD", "9000011"); res.Status != "EXISTS" {
		t.Fatalf("expected EXISTS when already in section, got %#v", res)
	}
	mode = "add"
	addedAID = 0
	if res := client.AddToSeason(context.Background(), loginFile, "BV1xx411c7mD", "9000011"); res.Status != "ADDED" {
		t.Fatalf("expected ADDED after post-add check, got %#v", res)
	}
}
