package ops

import (
	"strings"
	"testing"
)

func TestDashboardUIExposesOpenListControls(t *testing.T) {
	for _, marker := range []string{
		"accounts/openlist-targets",
		"delivery-openlist-tab",
		"delivery-openlist-form",
		"delivery-openlist-choices",
		"openlist_enabled:selectedOpenList.length>0",
		"openlist_target_ids:selectedOpenList",
		"openlist_remote_dir:openListDir.value.trim()",
		"tasks/' + encodeURIComponent(task.id) + '/reconcile",
		"回执强度：",
		"安全对账",
	} {
		if !strings.Contains(dashboardJS, marker) {
			t.Fatalf("OpenList dashboard UI missing %q", marker)
		}
	}
}
