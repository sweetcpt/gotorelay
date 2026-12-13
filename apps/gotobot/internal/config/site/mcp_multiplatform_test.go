package site

import "testing"

func TestMCPMultiPlatformURL(t *testing.T) {
	cases := []struct{ url, platform, kind, account string }{
		{"https://twitter.com/TestUser/status/12345", "x", "post", "testuser"},
		{"https://www.instagram.com/p/AbCde1/", "instagram", "p", ""},
		{"https://www.instagram.com/reel/AbCde1/", "instagram", "reel", ""},
		{"https://www.instagram.com/stories/Test.User/123456/", "instagram", "story", "test.user"},
		{"https://youtu.be/abcdefghijk", "youtube", "video", ""},
		{"https://www.youtube.com/watch?v=abcdefghijk", "youtube", "video", ""},
		{"https://www.bilibili.com/video/BV1xx411c7mD/", "bilibili", "video", ""},
		{"https://www.tiktok.com/@test/video/12345", "tiktok", "video", "test"},
	}
	for _, c := range cases {
		m, e := ParseMCPMedia(c.url)
		if e != nil || m.Platform != c.platform || m.Kind != c.kind || m.Account != c.account || m.ContentID == "" {
			t.Errorf("%s: %+v %v", c.url, m, e)
		}
	}
	for _, u := range []string{"https://x.com.evil.test/u/status/1", "https://x.com:443/u/status/1", "https://user@x.com/u/status/1", "http://x.com/u/status/1", "https://x.com/u/status/1?url=http://127.0.0.1", "https://www.instagram.com/stories/u/", "https://www.instagram.com/p/../", "https://www.instagram.com/p/%2e%2e/", "https://youtu.be/abcdefghijk?list=abc", "https://www.youtube.com/watch?v=abcdefghijk&v=zzzzzzzzzzz", "https://www.bilibili.com/video/BV1xx411c7mD?foo=bar", "file:///tmp/foo", "https://127.0.0.1/foo"} {
		if _, e := ParseMCPMedia(u); e == nil {
			t.Errorf("accepted %s", u)
		}
	}
}
