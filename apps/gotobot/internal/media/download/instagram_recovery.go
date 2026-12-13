package download

import (
	"context"
	"errors"

	"gotobot/internal/store"
)

// InstagramRecoveryState reports the persisted and configured generations without mutating them.
func (p *InstagramPoolRuntime) InstagramRecoveryState(ctx context.Context) (generation, configured int64, status string, err error) {
	manifest, _, err := p.chooseAccount("manual-download")
	if err != nil {
		return 0, 0, "", err
	}
	session, err := p.store.GetPlatformSession(ctx, "instagram_shared")
	return session.Generation, manifest.ResumeGeneration, session.Status, err
}

// RecoverPool is an explicit, operator-authorized recovery entry point.
// The caller must have independently verified that no orphaned child remains
// before confirming. The manifest must already contain the new generation.
// Both SQLite and the old Python state are updated under the legacy pool lock.
func (p *InstagramPoolRuntime) RecoverPool(ctx context.Context, previous, next int64, noOrphanVerified bool) error {
	if p == nil || p.store == nil || !noOrphanVerified || next <= previous || previous < 0 {
		return errors.New("Instagram pool recovery requires operator verification")
	}
	manifest, account, err := p.chooseAccount("manual-download")
	if err != nil {
		return err
	}
	if manifest.ResumeGeneration != next {
		return errors.New("Instagram pool manifest generation must be incremented")
	}
	unlock, err := lockInstagramLegacyPool(ctx, manifest.StateFile)
	if err != nil {
		return err
	}
	defer unlock()
	if err = p.verifyLockedBinding("manual-download", manifest, account); err != nil {
		return err
	}
	legacy, err := loadInstagramLegacyBridge(manifest.StateFile, previous)
	if err != nil {
		return err
	}
	saved, ok := legacy["generation"].(float64)
	if !ok || (saved != float64(previous) && saved != float64(next)) {
		return errors.New("Instagram legacy pool generation does not match")
	}
	current, err := p.store.GetPlatformSession(ctx, "instagram_shared")
	if err != nil {
		return err
	}
	switch {
	case current.Generation == next && current.Status == "active":
		if saved == float64(next) {
			// Already applied. Never clear a new legacy pause or claim.
			return nil
		}
		// A previous recovery committed SQLite but could not publish the
		// legacy file. The same verified request may finish the bridge write.
	case current.Generation == previous && saved == float64(previous):
		if current.Status != "paused" {
			if err = p.store.PausePlatformSession(ctx, "instagram_shared", previous, "interrupted"); err != nil {
				return err
			}
		}
		if err = p.store.ResetPlatformSessionInterruption(ctx, "instagram_shared", previous); err != nil && !errors.Is(err, store.ErrPlatformSessionInterrupted) {
			return err
		}
		if err = p.store.ResumePlatformSession(ctx, "instagram_shared", previous, next); err != nil {
			return err
		}
	default:
		return store.ErrPlatformSessionStaleGeneration
	}
	legacy["generation"] = float64(next)
	legacy["pause"] = ""
	legacy["in_flight"] = nil
	legacy["next_request"] = float64(0)
	return persistInstagramLegacyBridge(manifest.StateFile, legacy)
}

// RecoverAccount lifts only the specified login pause. It never resumes a
// stopped global pool or changes the stable login fingerprint.
func (p *InstagramPoolRuntime) RecoverAccount(ctx context.Context, source string, previous, next int64, verified bool) error {
	if p == nil || p.store == nil || !verified || previous < 0 || next <= previous {
		return errors.New("Instagram account recovery requires operator verification")
	}
	manifest, account, err := p.chooseAccount(source)
	if err != nil {
		return err
	}
	if account.generation != next {
		return errors.New("Instagram account manifest generation must be incremented")
	}
	unlock, err := lockInstagramLegacyPool(ctx, manifest.StateFile)
	if err != nil {
		return err
	}
	defer unlock()
	if err = p.verifyLockedBinding(source, manifest, account); err != nil {
		return err
	}
	if err = verifyLegacyPoolState(manifest.StateFile, manifest.ResumeGeneration, account.id, previous); err != nil {
		// The pool may be healthy while this login alone is blocked. Its legacy
		// account block must be checked explicitly below, never silently ignored.
		var raw map[string]any
		raw, err = loadInstagramLegacyBridge(manifest.StateFile, manifest.ResumeGeneration)
		if err != nil {
			return err
		}
		if raw["pause"] != "" && raw["pause"] != nil {
			return errors.New("Instagram pool is globally paused")
		}
		if raw["in_flight"] != nil {
			return errors.New("Instagram pool has unfinished work")
		}
		if gen, ok := raw["generation"].(float64); !ok || gen != float64(manifest.ResumeGeneration) {
			return errors.New("Instagram legacy pool generation mismatch")
		}
	}
	legacy, err := loadInstagramLegacyBridge(manifest.StateFile, manifest.ResumeGeneration)
	if err != nil {
		return err
	}
	accounts, ok := legacy["accounts"].(map[string]any)
	if !ok {
		return errors.New("Instagram legacy account state invalid")
	}
	saved, _ := accounts[account.id].(map[string]any)
	if saved == nil {
		saved = map[string]any{}
	}
	legacyGeneration, present := saved["generation"].(float64)
	if !present {
		legacyGeneration = float64(previous)
	}
	current, err := p.store.GetPlatformAccount(ctx, "instagram_shared", account.id)
	if err != nil {
		return err
	}
	switch {
	case current.Generation == next && current.Status == "active":
		if legacyGeneration == float64(next) {
			return nil
		}
		if legacyGeneration != float64(previous) {
			return store.ErrPlatformSessionStaleGeneration
		}
	case current.Generation == previous && legacyGeneration == float64(previous):
		if err = p.store.ResumePlatformAccount(ctx, "instagram_shared", account.id, manifest.ResumeGeneration, previous, next); err != nil {
			return err
		}
	default:
		return store.ErrPlatformSessionStaleGeneration
	}
	saved["generation"] = float64(next)
	saved["blocked"] = false
	accounts[account.id] = saved
	return persistInstagramLegacyBridge(manifest.StateFile, legacy)
}
