package ops

import "strings"

// ReconcileNativeAppliedSourceStates promotes SHOWROOM registry sources from
// "pending_apply" to "applied" once the Go-native collector runtime is actually
// polling them. The manual-apply planner only ever produces a preview plan and
// never flips state, so without this reconciliation the native Showroom sources
// stay "pending_apply" forever even though the Go recorder already owns them.
//
// Only enabled, pending_apply SHOWROOM sources whose exact native source key is
// actively running (and not startup-paused) are promoted; everything else is
// left untouched. It returns the number of sources promoted.
func (d *Dashboard) ReconcileNativeAppliedSourceStates(activeKeys, pausedKeys []string) int {
	if d == nil || d.sourceRegistry == nil {
		return 0
	}
	active := make(map[string]struct{}, len(activeKeys))
	for _, key := range activeKeys {
		if k := strings.ToLower(strings.TrimSpace(key)); k != "" {
			active[k] = struct{}{}
		}
	}
	paused := make(map[string]struct{}, len(pausedKeys))
	for _, key := range pausedKeys {
		if k := strings.ToLower(strings.TrimSpace(key)); k != "" {
			paused[k] = struct{}{}
		}
	}
	promoted := 0
	for _, source := range d.sourceRegistry.List() {
		if !source.Enabled || source.State != SourceStatePendingApply {
			continue
		}
		if !strings.EqualFold(strings.TrimSpace(source.Platform), "showroom") {
			continue
		}
		key := nativeSourceKey(source)
		if _, ok := active[key]; !ok {
			continue
		}
		if _, paused := paused[key]; paused {
			continue
		}
		if _, err := d.sourceRegistry.SetState(source.ID, SourceStateApplied); err == nil {
			promoted++
		}
	}
	return promoted
}
