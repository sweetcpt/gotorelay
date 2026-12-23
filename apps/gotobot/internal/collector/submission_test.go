package collectors

import (
	"context"
	"testing"
	"time"

	"gotobot/internal/scheduler/tasks"
)

type plannerFunc func(tasks.Task) (tasks.Task, error)

func (f plannerFunc) Plan(task tasks.Task) (tasks.Task, error) { return f(task) }

type recordingSubmitter struct {
	record tasks.Record
}

func TestTikTokSubmitterPreservesOriginalURLForBilibili(t *testing.T) {
	const sourceURL = "https://www.tiktok.com/@creator/video/123"
	sink := &recordingSubmitter{}
	planner := plannerFunc(func(task tasks.Task) (tasks.Task, error) {
		task.Deliveries = []tasks.Delivery{{TargetID: "bili-main", Platform: tasks.PlatformBilibili}}
		return task, nil
	})
	record, _, err := NewPostSubmitter(planner, sink).Submit(context.Background(), CollectedPost{
		Source: SourceIdentity{Platform: "tiktok", Account: "creator", ContentID: "123"},
		Text:   "原视频文案", URL: sourceURL,
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(record.Task.Deliveries) != 1 || record.Task.Deliveries[0].SourceURL != sourceURL {
		t.Fatalf("source URL was lost from planned delivery: %#v", record.Task.Deliveries)
	}
}

func (s *recordingSubmitter) Submit(ctx context.Context, record tasks.Record) (tasks.Record, bool, error) {
	s.record = record
	return record, false, nil
}

func TestPostSubmitterBuildsRoutedManagedTask(t *testing.T) {
	sink := &recordingSubmitter{}
	planner := plannerFunc(func(task tasks.Task) (tasks.Task, error) {
		task.Deliveries = []tasks.Delivery{{
			TargetID: "tg-main",
			Required: true,
			Status:   tasks.DeliveryPending,
		}}
		return task, nil
	})
	submitter := NewPostSubmitter(planner, sink)
	post := CollectedPost{
		Source: SourceIdentity{Platform: "x", Account: "creator", ContentID: "123"},
		Text:   "hello",
		URL:    "https://x.example/creator/status/123",
	}

	record, existing, err := submitter.Submit(context.Background(), post, nil)
	if err != nil {
		t.Fatalf("Submit: %v", err)
	}
	if existing {
		t.Fatal("new post reported as existing")
	}
	if sink.record.Task.Kind != tasks.KindForward || sink.record.Task.SourceOwnership != tasks.SourceOwnedByTGBot {
		t.Fatalf("unexpected task contract: %#v", sink.record.Task)
	}
	if sink.record.Task.Source.Site != "x" || sink.record.Task.Source.Account != "creator" || sink.record.Task.Source.ContentID != "123" {
		t.Fatalf("source was not preserved: %#v", sink.record.Task.Source)
	}
	if len(sink.record.Deliveries) != 1 || sink.record.Deliveries[0].TargetID != "tg-main" {
		t.Fatalf("route was not frozen before submission: %#v", sink.record.Deliveries)
	}
	if record.ID == "" || record.Task.ExternalKey != "x:creator:123" {
		t.Fatalf("unexpected record identity: %#v", record)
	}
}

func TestSocialSubmitterFormatsInstagramStoryAndXCaption(t *testing.T) {
	sink := &recordingSubmitter{}
	planner := plannerFunc(func(task tasks.Task) (tasks.Task, error) {
		task.Deliveries = []tasks.Delivery{{
			TargetID:          "tg-insx",
			Platform:          tasks.PlatformTelegram,
			SourceDisplayName: "天野 香乃愛",
			Required:          true,
			Status:            tasks.DeliveryPending,
		}}
		return task, nil
	})
	submitter := NewPostSubmitter(planner, sink)
	ts := time.Date(2026, 12, 13, 13, 58, 20, 0, time.UTC)

	rec, _, err := submitter.Submit(context.Background(), CollectedPost{
		Source:      SourceIdentity{Platform: "instagram", Account: "amano_konoa__", ContentID: "DhK7r_2mfBt-1"},
		Kind:        "instagram_story",
		URL:         "https://www.instagram.com/stories/amano_konoa__/DhK7r_2mfBt-1/",
		PublishedAt: ts,
	}, []string{"/tmp/amano_konoa___20261213_225820_DhK7r_2mfBt-1.jpg"})
	if err != nil {
		t.Fatal(err)
	}
	wantIG := "#天野香乃愛 #INS · <a href=\"https://www.instagram.com/stories/amano_konoa__/DhK7r_2mfBt-1/\">原链接</a>\n" +
		"2026-12-13 22:58:20 JST\n\n#tgbot #ins快拍"
	if rec.Task.Text != wantIG {
		t.Fatalf("IG story text = %q, want %q", rec.Task.Text, wantIG)
	}

	recX, _, err := submitter.Submit(context.Background(), CollectedPost{
		Source:      SourceIdentity{Platform: "x", Account: "amano_konoa", ContentID: "999"},
		Text:        "ありがとうございました！",
		URL:         "https://x.com/amano_konoa/status/999",
		PublishedAt: ts,
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	wantX := "#天野香乃愛 #X · <a href=\"https://x.com/amano_konoa/status/999\">原链接</a>\n" +
		"2026-12-13 22:58:20 JST\n\n<blockquote expandable>ありがとうございました！</blockquote>\n\n#tgbot #x动态"
	if recX.Task.Text != wantX {
		t.Fatalf("X text = %q, want %q", recX.Task.Text, wantX)
	}
}
