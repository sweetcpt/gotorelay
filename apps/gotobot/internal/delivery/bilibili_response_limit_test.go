package delivery

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestBilibiliCollectionRejectsOversizedResponse(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, strings.Repeat(" ", 4*1024*1024+1))
	}))
	defer server.Close()
	client := NewBilibiliCollectionClient(server.Client())
	if _, err := client.doJSON(context.Background(), http.MethodGet, server.URL, biliCookieJar{}, nil); err == nil {
		t.Fatal("oversized response accepted")
	}
}

func TestBilibiliCollectionAcceptsResponseAtLimit(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, strings.Repeat(" ", 4*1024*1024))
	}))
	defer server.Close()
	client := NewBilibiliCollectionClient(server.Client())
	data, err := client.doJSON(context.Background(), http.MethodGet, server.URL, biliCookieJar{}, nil)
	if err != nil || len(data) != 4*1024*1024 {
		t.Fatalf("size=%d err=%v", len(data), err)
	}
}
