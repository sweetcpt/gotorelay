package qqlink

import (
	"context"
	"crypto/md5"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestChunkStageErrorHidesSensitiveUnderlyingError(t *testing.T) {
	err := chunkStageError("part", errors.New("upload https://signed.example/token?secret=hidden"))
	var rejected *RejectedError
	if !errors.As(err, &rejected) || rejected.Stage != "chunk part" {
		t.Fatalf("stage error = %#v", err)
	}
	if strings.Contains(err.Error(), "signed.example") || strings.Contains(err.Error(), "hidden") {
		t.Fatalf("sensitive upload detail leaked: %v", err)
	}
}

func TestUploadChunkedProtocol(t *testing.T) {
	content := []byte("abcdefghij")
	var putBodies = map[string]string{}
	var finish []int
	var prepare map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "POST /v2/groups/group/upload_prepare":
			if r.Header.Get("Authorization") != "QQBot token" {
				t.Error("prepare did not use QQ authorization")
			}
			if err := json.NewDecoder(r.Body).Decode(&prepare); err != nil {
				t.Fatal(err)
			}
			w.Header().Set("Content-Type", "application/json")
			io.WriteString(w, `{"upload_id":"u1","block_size":"4","parts":[{"index":0,"block_size":"4","presigned_url":"`+serverURLPlaceholder+`/part/0"},{"index":1,"block_size":"4","presigned_url":"`+serverURLPlaceholder+`/part/1"},{"index":2,"block_size":"2","presigned_url":"`+serverURLPlaceholder+`/part/2"}]}`)
		case "PUT /part/0", "PUT /part/1", "PUT /part/2":
			if got := r.Header.Get("Authorization"); got != "" {
				t.Errorf("presigned PUT leaked Authorization: %q", got)
			}
			b, _ := io.ReadAll(r.Body)
			putBodies[r.URL.Path] = string(b)
			w.WriteHeader(http.StatusOK)
		case "POST /v2/groups/group/upload_part_finish":
			var body struct {
				Part int    `json:"part_index"`
				Size string `json:"block_size"`
				MD5  string `json:"md5"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Fatal(err)
			}
			finish = append(finish, body.Part)
			if body.Size == "" || body.MD5 == "" {
				t.Error("part finish omitted size or md5")
			}
			w.Header().Set("Content-Type", "application/json")
			io.WriteString(w, `{}`)
		case "POST /v2/groups/group/files":
			var body struct {
				Send bool   `json:"srv_send_msg"`
				ID   string `json:"upload_id"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Fatal(err)
			}
			if body.Send || body.ID != "u1" {
				t.Errorf("merge body unsafe: %+v", body)
			}
			w.Header().Set("Content-Type", "application/json")
			io.WriteString(w, `{"file_info":"fi1"}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	// The protocol test's response URLs are rewritten to the ephemeral server URL.
	serverURLPlaceholder = "http://127.0.0.1" + server.URL[len("http://127.0.0.1"):]

	dir := t.TempDir()
	path := filepath.Join(dir, "photo.bin")
	if err := os.WriteFile(path, content, 0600); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	info, _ := f.Stat()
	c := NewClient(Config{AppID: "app", Secret: "secret", Group: "group"})
	c.base = server.URL
	c.token = "token"
	c.expires = time.Now().Add(time.Hour)
	c.http = server.Client()
	got, err := c.uploadChunked(context.Background(), Operation{Path: path, Type: "image"}, f, info)
	if err != nil {
		t.Fatal(err)
	}
	if got != "fi1" || putBodies["/part/0"] != "abcd" || putBodies["/part/1"] != "efgh" || putBodies["/part/2"] != "ij" {
		t.Fatalf("unexpected upload result: %q %#v", got, putBodies)
	}
	if len(finish) != 3 || finish[0] != 0 || finish[1] != 1 || finish[2] != 2 {
		t.Fatalf("part finish order: %v", finish)
	}
	h1 := md5.Sum(content)
	h2 := sha1.Sum(content)
	if prepare["file_size"] != strconv.Itoa(len(content)) || prepare["md5"] != hex.EncodeToString(h1[:]) || prepare["sha1"] != hex.EncodeToString(h2[:]) || prepare["md5_10m"] != hex.EncodeToString(h1[:]) {
		t.Fatalf("hash/size prepare fields: %#v", prepare)
	}
}

var serverURLPlaceholder string

func TestUploadChunkedRejectsOverLimit(t *testing.T) {
	path := filepath.Join(t.TempDir(), "large.bin")
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Truncate(qqMaxChunkedUpload + 1); err != nil {
		t.Fatal(err)
	}
	info, _ := f.Stat()
	c := NewClient(Config{Group: "group"})
	_, err = c.uploadChunked(context.Background(), Operation{Path: path}, f, info)
	_ = f.Close()
	if err == nil {
		t.Fatal("expected size rejection")
	}
}

func TestMediaHashesRejectShortRead(t *testing.T) {
	path := filepath.Join(t.TempDir(), "short.bin")
	if err := os.WriteFile(path, []byte("abc"), 0600); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, _, _, err := hashMedia(ctx, f, 1); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled hash: %v", err)
	}
	if _, err := md5Section(ctx, f, 0, 1); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled part hash: %v", err)
	}
	if _, _, _, err := hashMedia(t.Context(), f, 4); err == nil {
		t.Fatal("hashMedia accepted a truncated section")
	}
	if _, err := md5Section(t.Context(), f, 0, 4); err == nil {
		t.Fatal("md5Section accepted a truncated section")
	}
}

func TestValidateChunkPartsSupportsZeroAndOneBasedIndices(t *testing.T) {
	// 0-based indexing
	parts0 := []chunkPart{
		{Index: 0, Size: 4},
		{Index: 1, Size: 6},
	}
	if err := validateChunkParts(parts0, 10); err != nil {
		t.Fatalf("expected 0-based parts to validate, got: %v", err)
	}

	// 1-based indexing (as returned by real QQ API)
	parts1 := []chunkPart{
		{Index: 1, Size: 10},
	}
	if err := validateChunkParts(parts1, 10); err != nil {
		t.Fatalf("expected 1-based single part to validate, got: %v", err)
	}

	parts1Multi := []chunkPart{
		{Index: 1, Size: 5},
		{Index: 2, Size: 5},
	}
	if err := validateChunkParts(parts1Multi, 10); err != nil {
		t.Fatalf("expected 1-based multi parts to validate, got: %v", err)
	}

	// Gap in indices
	partsGap := []chunkPart{
		{Index: 1, Size: 5},
		{Index: 3, Size: 5},
	}
	if err := validateChunkParts(partsGap, 10); err == nil {
		t.Fatal("expected gap in parts to fail")
	}
}

func TestUploadChunkedStageDiagnostics(t *testing.T) {
	cases := []struct {
		name        string
		handler     func(w http.ResponseWriter, r *http.Request)
		expectStage string
	}{
		{
			name: "prepare_transport_error",
			handler: func(w http.ResponseWriter, r *http.Request) {
				http.Error(w, "server error", http.StatusInternalServerError)
			},
			expectStage: "chunk prepare",
		},
		{
			name: "prepare_missing_upload_id",
			handler: func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				io.WriteString(w, `{"parts":[]}`)
			},
			expectStage: "chunk prepare receipt",
		},
		{
			name: "prepare_invalid_block_size",
			handler: func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				io.WriteString(w, `{"upload_id":"u1","block_size":"invalid"}`)
			},
			expectStage: "chunk prepare block size",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := httptest.NewServer(http.HandlerFunc(tc.handler))
			defer s.Close()
			dir := t.TempDir()
			path := filepath.Join(dir, "test.bin")
			if err := os.WriteFile(path, []byte("data1234"), 0600); err != nil {
				t.Fatal(err)
			}
			f, err := os.Open(path)
			if err != nil {
				t.Fatal(err)
			}
			defer f.Close()
			info, _ := f.Stat()
			c := NewClient(Config{Group: "group"})
			c.base = s.URL
			c.token = "token"
			c.expires = time.Now().Add(time.Hour)
			c.http = s.Client()
			_, err = c.uploadChunked(context.Background(), Operation{Path: path, Type: "image"}, f, info)
			if err == nil {
				t.Fatal("expected error, got nil")
			}
			var rejected *RejectedError
			if !errors.As(err, &rejected) {
				t.Fatalf("expected *RejectedError, got %T: %v", err, err)
			}
			if rejected.Stage != tc.expectStage {
				t.Fatalf("expected stage %q, got %q", tc.expectStage, rejected.Stage)
			}
		})
	}
}
