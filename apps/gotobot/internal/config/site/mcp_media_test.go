package site

import "testing"

func TestMCPMediaURL(t *testing.T) {
	canonical, account, content, err := MCPMediaURL("https://tiktok.com/@Example/video/123")
	if err != nil || canonical != "https://www.tiktok.com/@Example/video/123" || account != "example" || content != "123" {
		t.Fatal(canonical, account, content, err)
	}
	for _, raw := range []string{"--exec=bad", "file:///tmp/a", "https://127.0.0.1/a", "http://www.tiktok.com/@a/video/1", "https://www.tiktok.com.evil.test/@a/video/1", "https://www.tiktok.com@evil.test/@a/video/1", "https://www.tiktok.com:443/@a/video/1", "https://www.tiktok.com/@../video/1", "https://www.tiktok.com/@a/video/%31", "https://www.tiktok.com/@a/video/1?token=bad", "https://www.tiktok.com/@a/video/1#x", "https://vm.tiktok.com/a"} {
		if _, _, _, err := MCPMediaURL(raw); err == nil {
			t.Errorf("accepted %q", raw)
		}
	}
}
