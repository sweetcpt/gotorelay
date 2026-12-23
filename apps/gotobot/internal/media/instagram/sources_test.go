package instagram

import "testing"

func TestIndownCanonicalURLDeduplicatesVideoAndSkipsThumbnail(t *testing.T) {
	const video = "https://scontent.cdninstagram.com/video.mp4"
	const directQuery = "https://scontent.cdninstagram.com/video.mp4?efg=token"
	const proxy = "https://indown.io/fetch?url=https%3A%2F%2Fscontent.cdninstagram.com%2Fvideo.mp4%3Ffoo%3Dbar"
	const cover = "https://scontent.cdninstagram.com/cover.jpg"
	markup := "<div id=\"result\">" +
		"<a href=\"" + cover + "\">Download thumbnail</a>" +
		"<a href=\"" + video + "\">Download Video</a>" +
		"<video poster=\"" + cover + "\"><source src=\"" + proxy + "\"><source src=\"" + directQuery + "\"></video>" +
		"<a href=\"" + directQuery + "\">Download video</a>" +
		"<a href=\"https://scontent.cdninstagram.com/photo.jpg\">Download photo</a>" +
		"</div>"
	items := ParseIndownHTML(markup)
	if len(items) != 2 {
		t.Fatalf("expected video+photo with dedupe/skip, got %+v", items)
	}
	videoCount := 0
	for _, item := range items {
		if item.URL == cover || item.URL == proxy {
			t.Fatalf("thumbnail or duplicate proxy link was kept: %+v", item)
		}
		if item.Kind == "video" {
			videoCount++
			if item.URL != video {
				t.Fatalf("video URL = %q", item.URL)
			}
		}
	}
	if videoCount != 1 {
		t.Fatalf("video count = %d items=%+v", videoCount, items)
	}
}
