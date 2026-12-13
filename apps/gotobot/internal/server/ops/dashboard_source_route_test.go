package ops

import (
	"strings"
	"testing"
)

func TestDashboardSourceRoutesUseCapabilitySpecificRenderers(t *testing.T) {
	body := dashboardFunctionBody(t, dashboardJS, "async function renderSource", "async function renderStreamlinkSource")
	for _, want := range []string{
		"platform.id==='showroom'){await renderShowroom",
		"['x','instagram','youtube'].indexOf(platform.id)>=0){await renderIdentitySource",
		"platform.id==='streamlink'){await renderStreamlinkSource",
		"platform.id==='tiktok'){await renderTikTokSource",
		"['melink','joylink','tiktoklive'].indexOf(platform.id)>=0){await renderNativeCollectorSource",
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("renderSource missing %q", want)
		}
	}
	if strings.Contains(body, "await renderRegistrySource(view,notice,meta,platform);return;") {
		t.Fatal("source routes still fall through to the writable generic registry form")
	}
}

func dashboardFunctionBody(t *testing.T, source, startMarker, endMarker string) string {
	t.Helper()
	start := strings.Index(source, startMarker)
	if start < 0 {
		t.Fatalf("dashboard function start marker %q not found", startMarker)
	}
	endOffset := strings.Index(source[start+len(startMarker):], endMarker)
	if endOffset < 0 {
		t.Fatalf("dashboard function end marker %q not found after %q", endMarker, startMarker)
	}
	end := start + len(startMarker) + endOffset
	return source[start:end]
}
