package melink

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestChatIntegrityRejectsIncompletePages(t *testing.T) {
	cases := map[string]string{
		"empty response":          "",
		"missing data":            `{}`,
		"null list":               `{"data":null}`,
		"bad pagination":          `{"data":[],"nextPageId":{"unknown":1}}`,
		"bad text":                `{"data":[{"id":"1","textContent":{"newFormat":"body"}}]}`,
		"bad time":                `{"data":[{"id":"1","postedDate":"not-a-time"}]}`,
		"null attachment":         `{"data":[{"id":"1","chatMedia":[null]}]}`,
		"missing attachment URL":  `{"data":[{"id":"1","chatMedia":[{"id":"m"}]}]}`,
		"bad attachment URL":      `{"data":[{"id":"1","chatMedia":[{"id":"m","url":{"signed":"secret"}}]}]}`,
		"partial attachment list": `{"data":[{"id":"1","chatMedia":[{"id":"ok","url":"https://media.invalid/ok.jpg"},{}]}]}`,
	}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = io.WriteString(w, body)
			}))
			defer server.Close()
			client, err := NewClient(Config{APIBaseURL: server.URL, HTTPClient: server.Client()})
			if err != nil {
				t.Fatal(err)
			}
			page, err := client.GetChat(context.Background(), "7", ChatRequest{})
			if err == nil || len(page.Messages) != 0 {
				t.Fatalf("invalid page accepted: %#v, %v", page, err)
			}
			if strings.Contains(err.Error(), "secret") {
				t.Fatal("error contains response data")
			}
		})
	}
}

func TestChatIntegrityKeepsTextTimeAndAttachmentsTogether(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{"data":[
{"id":"first","textContent":"first body","postedDate":"2026-11-03T04:00:00+08:00","chatMedia":[{"id":"a","mediaUrl":"https://media.invalid/a.jpg","fileExtension":"jpg"},{"id":"b","fileUrl":"https://media.invalid/b.mp4","fileExtension":"mp4"}]},
{"id":"second","textContent":"second body","postedDate":"2026-11-03T04:01:00+08:00","chatMedia":[]}
],"nextPageId":0}`)
	}))
	defer server.Close()
	client, err := NewClient(Config{APIBaseURL: server.URL, HTTPClient: server.Client()})
	if err != nil {
		t.Fatal(err)
	}
	page, err := client.GetChat(context.Background(), "7", ChatRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Messages) != 2 {
		t.Fatalf("messages=%d", len(page.Messages))
	}
	first, second := page.Messages[0], page.Messages[1]
	if first.ID != "first" || first.Text != "first body" || len(first.Media) != 2 || first.Media[0].ID != "a" || first.Media[1].ID != "b" {
		t.Fatalf("first message association lost: %#v", first)
	}
	want := time.Date(2026, 11, 2, 20, 0, 0, 0, time.UTC)
	if !first.PublishedAt.Equal(want) || second.ID != "second" || second.Text != "second body" || len(second.Media) != 0 || !second.PublishedAt.Equal(want.Add(time.Minute)) {
		t.Fatalf("message time/text association lost: %#v %#v", first, second)
	}
}
