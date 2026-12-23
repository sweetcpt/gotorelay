package telegram

import (
	"strings"
	"testing"

	"github.com/gotd/td/tg"
)

const testHTMLCaption = "#demo #INS · <a href=\"https://e.example/x\">原链接</a>\n" +
	"2026-01-01 00:00:00 JST\n\n<blockquote expandable>正文</blockquote>\n\n#tgbot #ins快拍"

func TestNewSingleMediaRequestInvertsCaptionAboveMedia(t *testing.T) {
	req, err := newSingleMediaRequest(nil, &tg.InputMediaUploadedPhoto{}, testHTMLCaption, false)
	if err != nil {
		t.Fatal(err)
	}
	if !req.InvertMedia {
		t.Fatal("InvertMedia / show_caption_above_media not enabled for single media")
	}
	if strings.TrimSpace(req.Message) == "" || len(req.Entities) == 0 {
		t.Fatalf("caption was not rendered to message+entities: %q entities=%d", req.Message, len(req.Entities))
	}
	if !strings.Contains(req.Message, "正文") {
		t.Fatalf("caption body missing from message: %q", req.Message)
	}
}

func TestNewSingleMediaRequestProtectSetsNoforwards(t *testing.T) {
	req, err := newSingleMediaRequest(nil, &tg.InputMediaUploadedPhoto{}, "hi", true)
	if err != nil {
		t.Fatal(err)
	}
	if !req.InvertMedia || !req.Noforwards {
		t.Fatalf("invert=%v noforwards=%v, want both true", req.InvertMedia, req.Noforwards)
	}
}

func TestBuildAlbumRequestInvertsGroupCaptionOnceWithDistinctIDs(t *testing.T) {
	medias := []tg.InputMediaClass{&tg.InputMediaUploadedPhoto{}, &tg.InputMediaUploadedPhoto{}}
	req, err := buildAlbumRequest(nil, medias, testHTMLCaption, false, 1000)
	if err != nil {
		t.Fatal(err)
	}
	if !req.InvertMedia {
		t.Fatal("album InvertMedia not enabled")
	}
	if len(req.MultiMedia) != 2 {
		t.Fatalf("album items = %d, want 2", len(req.MultiMedia))
	}
	if strings.TrimSpace(req.MultiMedia[0].Message) == "" || len(req.MultiMedia[0].Entities) == 0 {
		t.Fatal("first album item must carry the group caption")
	}
	if req.MultiMedia[1].Message != "" {
		t.Fatalf("second album item must not repeat the caption: %q", req.MultiMedia[1].Message)
	}
	if req.MultiMedia[0].RandomID == req.MultiMedia[1].RandomID {
		t.Fatal("album item random ids must be distinct")
	}
}

func TestBuildAlbumInputMediaTypes(t *testing.T) {
	if _, ok := buildAlbumInputMedia(nil, "a.jpg").(*tg.InputMediaUploadedPhoto); !ok {
		t.Fatal("jpg must map to InputMediaUploadedPhoto")
	}
	video, ok := buildAlbumInputMedia(nil, "a.mp4").(*tg.InputMediaUploadedDocument)
	if !ok {
		t.Fatal("mp4 must map to InputMediaUploadedDocument")
	}
	if len(video.Attributes) < 2 {
		t.Fatalf("video attributes missing: %+v", video.Attributes)
	}
	archive, ok := buildAlbumInputMedia(nil, "a.zip").(*tg.InputMediaUploadedDocument)
	if !ok || !archive.ForceFile {
		t.Fatal("non-media file must stay a forced document (no inversion path)")
	}
}
