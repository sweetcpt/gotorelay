package api

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"gotobot/internal/scheduler/tasks"
)

func TestMCPPythonForwardBindsExactContentIdentity(t *testing.T) {
	key := strings.Repeat("fixture-key-", 4)
	srv := &Server{planner: fixedPlanner{}, submitter: forwardConflictSubmitter{}}
	srv.SetMCPMediaPlatforms([]string{"x", "instagram", "youtube"})
	srv.SetMCPPythonForwardValidator(key, func(context.Context, string, tasks.Task) error { return nil })
	for _, tc := range []struct {
		platform, account, url, id string
		valid                      bool
	}{
		{"x", "fixture", "https://x.com/fixture/status/123456789012", "123456789012", true},
		{"x", "fixture", "https://x.com/fixture/status/123456789012", "123456789013", false},
		{"instagram", "fixture", "https://www.instagram.com/p/AbCdEf/", "AbCdEf", true},
		{"instagram", "fixture", "https://www.instagram.com/p/AbCdEf/", "abcdef", false},
		{"instagram", "fixture", "https://www.instagram.com/stories/fixture/123456/", "123457", false},
		{"youtube", "fixture-channel", "https://www.youtube.com/watch?v=abcdefghijk", "abcdefghijk", true},
		{"youtube", "fixture-channel", "https://www.youtube.com/watch?v=abcdefghijk", "abcdefghijK", false},
	} {
		t.Run(tc.platform+"/"+tc.id, func(t *testing.T) {
			source := tasks.RouteSource{Site: tc.platform, Account: tc.account, ContentID: tc.id}
			raw := tasks.Task{Source: source, URL: tc.url, ID: "legacy-social-get-" + strings.TrimPrefix(legacyForwardSourceTaskID(source), "source-forward-")}
			b, e := json.Marshal(raw)
			if e != nil {
				t.Fatal(e)
			}
			req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8765/forward", bytes.NewReader(b))
			req.RemoteAddr = "127.0.0.1:23456"
			operation := "fixture-op-content"
			mac := hmac.New(sha256.New, []byte(key))
			mac.Write([]byte(operation + "\n"))
			mac.Write(b)
			req.Header.Set("X-MCP-Python-Operation", operation)
			req.Header.Set("X-MCP-Python-Signature", hex.EncodeToString(mac.Sum(nil)))
			out, _, e := srv.decodePythonForward(req)
			if tc.valid {
				if e != nil || out.Source.ContentID != tc.id {
					t.Fatalf("exact identity rejected: %v", e)
				}
			} else if e == nil {
				t.Fatal("signed mismatched content accepted")
			}
		})
	}
}
