package melink

import (
	"context"
	"encoding/base64"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

type linkTransportFunc func(*http.Request) (*http.Response, error)

func (f linkTransportFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func linkReply(code int, data string) (*http.Response, error) {
	if code == 0 {
		return nil, context.DeadlineExceeded
	}
	return &http.Response{StatusCode: code, Body: io.NopCloser(strings.NewReader(data))}, nil
}

func testAccess(exp string) string {
	encode := base64.RawURLEncoding.EncodeToString
	return encode([]byte(`{"alg":"RS256"}`)) + "." + encode([]byte(`{"exp":`+exp+`}`)) + "." + encode([]byte("fixture"))
}

func renewalClient(t *testing.T, service, access string, transport linkTransportFunc, save TokenSaver) *Client {
	t.Helper()
	c, err := NewClient(Config{
		Service: service, APIBaseURL: "https://api.invalid", AuthBaseURL: "https://auth.invalid",
		TalkRoomPath: "/" + service + "/rooms", RefreshPath: "/" + service + "/refresh", ChatPathTemplate: "/chat/{room_id}",
		UserAgent: "fixture", AccessToken: access, RefreshToken: "fixture", Username: "fixture", Password: "fixture",
		HTTPClient: &http.Client{Transport: transport}, Now: func() time.Time { return time.Unix(2000, 0) },
		SaveTokens: save,
	})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

const roomList = `{"data":{"talkRooms":[{"id":1}]}}`
const renewed = `{"data":{"accessToken":"replacement","refreshToken":"rotated"}}`

func TestLINKRenewal(t *testing.T) {
	for _, service := range []string{ServiceMELink, ServiceJOYLink} {
		for _, tc := range []struct {
			name, access, body      string
			first, refresh, recheck int
			saveFail, ok            bool
			want                    string
		}{
			{"valid", testAccess("3000"), roomList, 200, -1, -1, false, true, "G"},
			{"expired", testAccess("1999"), "{ }", 200, 200, 200, false, true, "GRG"},
			{"empty", testAccess("3000"), `{"data":{"talkRooms":[]}}`, 200, -1, -1, false, true, "G"},
			{"empty-expired", testAccess("1999"), `{"data":{"talkRooms":[]}}`, 200, -1, -1, false, true, "G"},
			{"no-refresh", testAccess("1999"), "{}", 200, -1, -1, false, false, "G"},
			{"still-empty", testAccess("1999"), "{}", 200, 200, 200, false, false, "GRG"},
			{"opaque", "opaque", "{}", 200, -1, -1, false, false, "G"},
			{"future", testAccess("3000"), "{}", 200, -1, -1, false, false, "G"},
			{"bad-exp", testAccess("null"), "{}", 200, -1, -1, false, false, "G"},
			{"missing-list", testAccess("1999"), `{"data":{}}`, 200, -1, -1, false, false, "G"},
			{"forbidden", "opaque", "", 403, -1, -1, false, false, "G"},
			{"limited", "opaque", "", 429, -1, -1, false, false, "G"},
			{"timeout", "opaque", "", 0, -1, -1, false, false, "G"},
			{"refresh-forbidden", "opaque", "", 401, 403, -1, false, false, "GR"},
			{"refresh-limited", "opaque", "", 401, 429, -1, false, false, "GR"},
			{"refresh-timeout", "opaque", "", 401, 0, -1, false, false, "GR"},
			{"save", "opaque", "", 401, 200, -1, true, false, "GR"},
			{"again", "opaque", "", 401, 200, 401, false, false, "GRG"},
			{"recheck-server", "opaque", "", 401, 200, 503, false, false, "GRG"},
		} {
			t.Run(service+"/"+tc.name, func(t *testing.T) {
				seq := ""
				saves := 0
				c := renewalClient(t, service, tc.access, func(r *http.Request) (*http.Response, error) {
					switch r.Method + " " + r.URL.Path {
					case "GET /" + service + "/rooms":
						seq += "G"
						if seq == "G" {
							return linkReply(tc.first, tc.body)
						}
						if r.Header.Get("Authorization") != "Bearer replacement" || saves != 1 || r.URL.Query().Get("page") != "2" {
							t.Fatal("unexpected recheck")
						}
						if tc.name == "still-empty" {
							return linkReply(tc.recheck, "{}")
						}
						return linkReply(tc.recheck, roomList)
					case "POST /" + service + "/refresh":
						seq += "R"
						return linkReply(tc.refresh, renewed)
					default:
						t.Fatal("unexpected login or request")
						return nil, nil
					}
				}, func(context.Context, TokenPair) error {
					saves++
					if tc.saveFail {
						return errors.New("disk")
					}
					return nil
				})
				if tc.name == "no-refresh" {
					c.refreshToken = ""
				}
				wantRooms := 1
				if strings.HasPrefix(tc.name, "empty") {
					wantRooms = 0
				}
				rooms, err := c.GetTalkRooms(context.Background(), 2)
				if seq != tc.want || (err == nil) != tc.ok || tc.ok && len(rooms) != wantRooms {
					t.Fatalf("sequence %s rooms %d err %v", seq, len(rooms), err)
				}
				if tc.saveFail && (saves != 1 || c.accessToken != tc.access) {
					t.Fatal("failed save changed credentials")
				}
			})
		}
	}
}

func TestLINKConcurrentRenewal(t *testing.T) {
	for _, code := range []int{200, 429} {
		const n = 8
		var initial, refresh atomic.Int32
		ready := make(chan struct{})
		c := renewalClient(t, ServiceMELink, "opaque", func(r *http.Request) (*http.Response, error) {
			if r.Method == "POST" {
				refresh.Add(1)
				return linkReply(code, renewed)
			}
			if r.Header.Get("Authorization") == "Bearer replacement" {
				return linkReply(200, roomList)
			}
			if initial.Add(1) == n {
				close(ready)
			}
			<-ready
			return linkReply(401, "")
		}, nil)
		results := make(chan error, n)
		for range n {
			go func() { _, err := c.GetTalkRooms(context.Background(), 1); results <- err }()
		}
		for range n {
			if err := <-results; (err == nil) != (code == 200) {
				t.Fatalf("status %d error %v", code, err)
			}
		}
		if refresh.Load() != 1 {
			t.Fatalf("status %d auth requests %d", code, refresh.Load())
		}
	}
}

func TestLINKRefreshPreservesExistingRefreshTokenWhenOmitted(t *testing.T) {
	for _, service := range []string{ServiceMELink, ServiceJOYLink} {
		t.Run(service, func(t *testing.T) {
			var saved TokenPair
			calls := 0
			c := renewalClient(t, service, testAccess("1999"), func(r *http.Request) (*http.Response, error) {
				calls++
				if r.Method == "POST" {
					return linkReply(200, `{"data":{"accessToken":"replacement"}}`)
				}
				if calls == 1 {
					return linkReply(200, "{}")
				}
				return linkReply(200, roomList)
			}, func(_ context.Context, pair TokenPair) error {
				saved = pair
				return nil
			})
			c.refreshToken = "keep-this-refresh"
			rooms, err := c.GetTalkRooms(context.Background(), 1)
			if err != nil || len(rooms) != 1 {
				t.Fatalf("rooms %d err %v", len(rooms), err)
			}
			if saved.AccessToken != "replacement" || saved.RefreshToken != "keep-this-refresh" {
				t.Fatalf("expected preserved refresh token on save, got %+v", saved)
			}
			if c.refreshToken != "keep-this-refresh" {
				t.Fatalf("expected preserved refresh token in memory")
			}
		})
	}
}
