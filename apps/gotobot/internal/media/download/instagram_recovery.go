package download

import (
	"context"
	"errors"

	"gotobot/internal/store"
)

// InstagramRecoveryState reports the SQLite-persisted and configured
// generations. It does not inspect or mutate the retired JSON state file.
func (p *InstagramPoolRuntime) InstagramRecoveryState(ctx context.Context) (generation, configured int64, status string, err error) {
	manifest, _, err := p.chooseAccount("manual-download")
	if err != nil {
		return 0, 0, "", err
	}
	session, err := p.store.GetPlatformSession(ctx, "instagram_shared")
	if err != nil {
		return 0, 0, "", err
	}
	runtimeState, err := p.store.GetPlatformSessionRuntime(ctx, "instagram_shared")
	if err != nil {
		return 0, 0, "", err
	}
	status = session.Status
	if runtimeState.Interrupted || runtimeState.Token != "" {
		status = "interrupted"
	}
	return session.Generation, manifest.ResumeGeneration, status, nil
}

// RecoverPool is an explicit operator-authorized recovery entry point. The
// caller must have independently verified that no orphaned child remains and
// the manifest must already contain the incremented generation. SQLite is the
// only state authority; the state_file path is used only for the shared lock.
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
	current, err := p.store.GetPlatformSession(ctx, "instagram_shared")
	if err != nil {
		return err
	}
	runtimeState, err := p.store.GetPlatformSessionRuntime(ctx, "instagram_shared")
	if err != nil {
		return err
	}
	if current.Generation == next && current.Status == "active" && !runtimeState.Interrupted && runtimeState.Token == "" {
		return nil
	}
	if current.Generation != previous {
		return store.ErrPlatformSessionStaleGeneration
	}
	if current.Status != "paused" {
		if err := p.store.PausePlatformSession(ctx, "instagram_shared", previous, "interrupted"); err != nil {
			return err
		}
	}
	if runtimeState.Interrupted || runtimeState.Token != "" {
		if err := p.store.ResetPlatformSessionInterruption(ctx, "instagram_shared", previous); err != nil && !errors.Is(err, store.ErrPlatformSessionInterrupted) {
			return err
		}
	}
	return p.store.ResumePlatformSession(ctx, "instagram_shared", previous, next)
}

// RecoverAccount lifts only the specified login pause. It never resumes a
// stopped global pool, changes the stable login fingerprint, or clears a pool
// interruption. Account generation must be incremented in the manifest.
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
	pool, err := p.store.GetPlatformSession(ctx, "instagram_shared")
	if err != nil {
		return err
	}
	if pool.Status != "active" || pool.Generation != manifest.ResumeGeneration {
		return errors.New("Instagram pool is globally paused or requires recovery")
	}
	runtimeState, err := p.store.GetPlatformSessionRuntime(ctx, "instagram_shared")
	if err != nil {
		return err
	}
	if runtimeState.Interrupted || runtimeState.Token != "" {
		return errors.New("Instagram pool has unfinished work")
	}
	current, err := p.store.GetPlatformAccount(ctx, "instagram_shared", account.id)
	if err != nil {
		return err
	}
	if current.Fingerprint != account.fingerprint {
		return store.ErrPlatformSessionIdentityChanged
	}
	if current.Generation == next && current.Status == "active" {
		return nil
	}
	if current.Generation != previous {
		return store.ErrPlatformSessionStaleGeneration
	}
	if current.Status != "paused" {
		return store.ErrPlatformSessionNotPaused
	}
	return p.store.ResumePlatformAccount(ctx, "instagram_shared", account.id, manifest.ResumeGeneration, previous, next)
}
