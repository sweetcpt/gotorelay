package store

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

type legacyInstagramPoolManifest struct {
	CookieDir        string                               `json:"cookie_dir"`
	StateFile        string                               `json:"state_file"`
	ResumeGeneration int64                                `json:"resume_generation"`
	Accounts         []legacyInstagramPoolManifestAccount `json:"accounts"`
	Bindings         map[string]string                    `json:"bindings"`
}

type legacyInstagramPoolManifestAccount struct {
	ID               string `json:"id"`
	Cookie           string `json:"cookie"`
	ResumeGeneration int64  `json:"resume_generation"`
}

type legacyInstagramPoolAccountState struct {
	Generation  *int64  `json:"generation"`
	Blocked     bool    `json:"blocked"`
	Login       string  `json:"login"`
	LastOutcome string  `json:"last_outcome"`
	LastSuccess float64 `json:"last_success"`
	LastFailure float64 `json:"last_failure"`
	LastUsed    float64 `json:"last_used"`
}

type legacyInstagramPoolState struct {
	Version     int                                        `json:"version"`
	Generation  int64                                      `json:"generation"`
	Pause       string                                     `json:"pause"`
	InFlight    json.RawMessage                            `json:"in_flight"`
	NextRequest float64                                    `json:"next_request"`
	Accounts    map[string]legacyInstagramPoolAccountState `json:"accounts"`
	Discoveries map[string]float64                         `json:"discoveries"`
}

var instagramPoolAccountIDPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)
var instagramCookieIdentityPattern = regexp.MustCompile(`^[0-9]+$`)

// ProjectLegacyInstagramPoolManifest creates the immutable SQLite pool and
// account identities from the reviewed manifest and current Cookie files.
// Only SHA-256 login fingerprints are persisted; Cookie values never enter DB.
func (s *Store) ProjectLegacyInstagramPoolManifest(ctx context.Context) (int, error) {
	if err := s.MigratePlatformSessionRuntime(ctx); err != nil {
		return 0, err
	}
	tx, err := s.write.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	digest, expected, prior, err := projectionState(ctx, tx, LegacyInstagramPoolManifest)
	if err != nil {
		return 0, err
	}
	if prior >= 0 {
		return prior, nil
	}
	if expected != 1 {
		return 0, errors.New("Instagram pool manifest must contain one root record")
	}
	var raw string
	if err := tx.QueryRowContext(ctx, `SELECT payload_json FROM legacy_records WHERE source_kind=? AND record_key='root'`, LegacyInstagramPoolManifest).Scan(&raw); err != nil {
		return 0, err
	}
	var manifest legacyInstagramPoolManifest
	if err := json.Unmarshal([]byte(raw), &manifest); err != nil {
		return 0, errors.New("invalid legacy Instagram pool manifest")
	}
	if !filepath.IsAbs(manifest.CookieDir) || !filepath.IsAbs(manifest.StateFile) || manifest.ResumeGeneration < 0 || len(manifest.Accounts) == 0 || manifest.Bindings == nil {
		return 0, errors.New("legacy Instagram pool manifest paths or generations invalid")
	}
	cookieDir := filepath.Clean(manifest.CookieDir)
	statePath := filepath.Clean(manifest.StateFile)
	if statePath == cookieDir || pathIsWithin(cookieDir, statePath) {
		return 0, errors.New("legacy Instagram pool state path overlaps Cookie directory")
	}
	dirInfo, err := os.Lstat(cookieDir)
	if err != nil || !dirInfo.IsDir() || dirInfo.Mode()&os.ModeSymlink != 0 {
		return 0, errors.New("legacy Instagram Cookie directory is unsafe")
	}
	seenIDs := make(map[string]struct{}, len(manifest.Accounts))
	seenCookies := make(map[string]struct{}, len(manifest.Accounts))
	seenFingerprints := make(map[string]struct{}, len(manifest.Accounts))
	accounts := make([]legacyInstagramPoolManifestAccount, 0, len(manifest.Accounts))
	for _, account := range manifest.Accounts {
		if !instagramPoolAccountIDPattern.MatchString(account.ID) || account.ResumeGeneration < 0 || filepath.Base(account.Cookie) != account.Cookie || !strings.HasSuffix(account.Cookie, ".cookies") {
			return 0, errors.New("legacy Instagram pool account entry invalid")
		}
		if _, exists := seenIDs[account.ID]; exists {
			return 0, errors.New("duplicate legacy Instagram pool account")
		}
		if _, exists := seenCookies[account.Cookie]; exists {
			return 0, errors.New("duplicate legacy Instagram pool Cookie file")
		}
		fingerprint, err := instagramCookieFingerprint(filepath.Join(cookieDir, account.Cookie))
		if err != nil {
			return 0, fmt.Errorf("legacy Instagram account %s Cookie identity invalid: %w", account.ID, err)
		}
		if _, exists := seenFingerprints[fingerprint]; exists {
			return 0, errors.New("legacy Instagram pool contains duplicate login identities")
		}
		seenIDs[account.ID] = struct{}{}
		seenCookies[account.Cookie] = struct{}{}
		seenFingerprints[fingerprint] = struct{}{}
		accounts = append(accounts, account)
	}
	for source, account := range manifest.Bindings {
		if strings.TrimSpace(source) == "" {
			return 0, errors.New("legacy Instagram pool binding source is empty")
		}
		if _, ok := seenIDs[account]; !ok {
			return 0, errors.New("legacy Instagram pool binding references an unknown account")
		}
	}
	if info, err := os.Lstat(statePath); err == nil {
		if !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
			return 0, errors.New("legacy Instagram pool state path is not a regular file")
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return 0, err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO platform_sessions(pool_name,status,generation) VALUES('instagram_shared','active',?)`, manifest.ResumeGeneration); err != nil {
		return 0, err
	}
	for _, account := range accounts {
		fingerprint, err := instagramCookieFingerprint(filepath.Join(cookieDir, account.Cookie))
		if err != nil {
			return 0, err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO platform_session_accounts(pool_name,account_id,fingerprint,status,generation) VALUES('instagram_shared',?,?,'active',?)`, account.ID, fingerprint, account.ResumeGeneration); err != nil {
			return 0, err
		}
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO platform_session_runtime(pool_name) VALUES('instagram_shared')`); err != nil {
		return 0, err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO legacy_projections(source_kind,sha256,record_count) VALUES(?,?,?)`, LegacyInstagramPoolManifest, digest, expected); err != nil {
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return expected, nil
}

// ProjectLegacyInstagramPoolState moves pause, in-flight, cooldown, account
// block and discovery markers into SQLite without clearing or advancing any
// generation. A mismatch is retained as a fail-closed generation review.
func (s *Store) ProjectLegacyInstagramPoolState(ctx context.Context) (int, error) {
	if err := s.MigratePlatformSessionRuntime(ctx); err != nil {
		return 0, err
	}
	tx, err := s.write.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	digest, expected, prior, err := projectionState(ctx, tx, LegacyInstagramPoolState)
	if err != nil {
		return 0, err
	}
	if prior >= 0 {
		return prior, nil
	}
	if expected != 1 {
		return 0, errors.New("Instagram pool state must contain one root record")
	}
	var poolStatus, poolPause, runtimeToken, runtimeAccount, runtimeOperation string
	var poolGeneration, nextRequestAt, interrupted int64
	if err := tx.QueryRowContext(ctx, `SELECT status,pause_reason,generation FROM platform_sessions WHERE pool_name='instagram_shared'`).Scan(&poolStatus, &poolPause, &poolGeneration); err != nil {
		return 0, fmt.Errorf("Instagram pool manifest must be projected first: %w", err)
	}
	if err := tx.QueryRowContext(ctx, `SELECT token,account_id,operation_key,next_request_at,interrupted FROM platform_session_runtime WHERE pool_name='instagram_shared'`).Scan(&runtimeToken, &runtimeAccount, &runtimeOperation, &nextRequestAt, &interrupted); err != nil {
		return 0, err
	}
	var discoveryCount, accountRuntimeCount int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM platform_session_discoveries WHERE pool_name='instagram_shared'`).Scan(&discoveryCount); err != nil {
		return 0, err
	}
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM platform_session_accounts WHERE pool_name='instagram_shared' AND (status!='active' OR pause_reason!='' OR paused_at>0 OR last_outcome!='' OR last_success_at>0 OR last_failure_at>0 OR last_used_at>0)`).Scan(&accountRuntimeCount); err != nil {
		return 0, err
	}
	if poolStatus != "active" || poolPause != "" || runtimeToken != "" || runtimeAccount != "" || runtimeOperation != "" || nextRequestAt != 0 || interrupted != 0 || discoveryCount != 0 || accountRuntimeCount != 0 {
		return 0, errors.New("SQLite Instagram runtime already contains state; refusing to overwrite it with legacy JSON")
	}
	var raw string
	if err := tx.QueryRowContext(ctx, `SELECT payload_json FROM legacy_records WHERE source_kind=? AND record_key='root'`, LegacyInstagramPoolState).Scan(&raw); err != nil {
		return 0, err
	}
	var state legacyInstagramPoolState
	if err := json.Unmarshal([]byte(raw), &state); err != nil || state.Version != 1 || state.Generation < 0 || state.Accounts == nil || state.Discoveries == nil || math.IsNaN(state.NextRequest) || math.IsInf(state.NextRequest, 0) || state.NextRequest < 0 || state.NextRequest > float64(time.Now().Add(time.Hour).Unix()) {
		return 0, errors.New("invalid legacy Instagram pool state")
	}
	manifestGeneration := poolGeneration
	var knownAccounts int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM platform_session_accounts WHERE pool_name='instagram_shared'`).Scan(&knownAccounts); err != nil {
		return 0, err
	}
	if knownAccounts == 0 {
		return 0, errors.New("Instagram pool manifest has no account identities")
	}
	var pauseReason string
	if strings.TrimSpace(state.Pause) != "" {
		pauseReason = strings.TrimSpace(state.Pause)
		if !validPlatformPauseReason(pauseReason) {
			return 0, errors.New("legacy Instagram pool pause reason is invalid")
		}
	}
	inFlight := len(state.InFlight) > 0 && string(state.InFlight) != "null"
	if inFlight && pauseReason == "" {
		pauseReason = "interrupted"
	}
	if state.Generation != manifestGeneration && pauseReason == "" {
		pauseReason = "generation_review"
	}
	poolStatus = "active"
	var pausedAt int64
	if pauseReason != "" {
		poolStatus = "paused"
		pausedAt = time.Now().UTC().Unix()
	}
	if _, err := tx.ExecContext(ctx, `UPDATE platform_sessions SET status=?,generation=?,pause_reason=?,paused_at=? WHERE pool_name='instagram_shared'`, poolStatus, state.Generation, pauseReason, pausedAt); err != nil {
		return 0, err
	}
	for accountID, saved := range state.Accounts {
		var fingerprint string
		var manifestAccountGeneration int64
		if err := tx.QueryRowContext(ctx, `SELECT fingerprint,generation FROM platform_session_accounts WHERE pool_name='instagram_shared' AND account_id=?`, accountID).Scan(&fingerprint, &manifestAccountGeneration); err != nil {
			return 0, fmt.Errorf("legacy Instagram state references unknown account %q: %w", accountID, err)
		}
		savedGeneration := manifestAccountGeneration
		if saved.Generation != nil {
			savedGeneration = *saved.Generation
		}
		if savedGeneration < 0 || (saved.Login != "" && saved.Login != fingerprint) {
			return 0, fmt.Errorf("legacy Instagram account %q identity or generation invalid", accountID)
		}
		status, reason := "active", ""
		if saved.Blocked {
			status, reason = "paused", "auth_expired"
		} else if savedGeneration != manifestAccountGeneration {
			status, reason = "paused", "generation_review"
		}
		if saved.LastOutcome != "" && !validPlatformPauseReason(saved.LastOutcome) && saved.LastOutcome != "failed" && saved.LastOutcome != "ok" && saved.LastOutcome != "timeout" && saved.LastOutcome != "launch_failed" {
			return 0, fmt.Errorf("legacy Instagram account %q outcome invalid", accountID)
		}
		pausedAt := int64(0)
		if status == "paused" {
			pausedAt = time.Now().UTC().Unix()
		}
		if _, err := tx.ExecContext(ctx, `UPDATE platform_session_accounts SET generation=?,status=?,pause_reason=?,paused_at=?,last_outcome=?,last_success_at=?,last_failure_at=?,last_used_at=? WHERE pool_name='instagram_shared' AND account_id=?`, savedGeneration, status, reason, pausedAt, saved.LastOutcome, legacyUnixSeconds(saved.LastSuccess), legacyUnixSeconds(saved.LastFailure), legacyUnixSeconds(saved.LastUsed), accountID); err != nil {
			return 0, err
		}
	}
	nextRequestAt = int64(state.NextRequest * float64(time.Second))
	if _, err := tx.ExecContext(ctx, `UPDATE platform_session_runtime SET next_request_at=?,interrupted=?,token='',account_id='',operation_key='',started_at=0 WHERE pool_name='instagram_shared'`, nextRequestAt, boolInt(inFlight)); err != nil {
		return 0, err
	}
	for operation, claimedAt := range state.Discoveries {
		if !isSHA256Hex(operation) || math.IsNaN(claimedAt) || math.IsInf(claimedAt, 0) || claimedAt < 0 {
			return 0, errors.New("legacy Instagram discovery ledger is invalid")
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO platform_session_discoveries(pool_name,operation_key,claimed_at) VALUES('instagram_shared',?,?)`, operation, int64(claimedAt*float64(time.Second))); err != nil {
			return 0, err
		}
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO legacy_projections(source_kind,sha256,record_count) VALUES(?,?,?)`, LegacyInstagramPoolState, digest, expected); err != nil {
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return expected, nil
}

func instagramCookieFingerprint(path string) (string, error) {
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 || info.Size() > 1<<20 {
		return "", errors.New("Cookie file is unavailable or unsafe")
	}
	file, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer file.Close()
	var identities = map[string]struct{}{}
	sessionSeen := false
	sessionExpires := int64(-1)
	scanner := bufio.NewScanner(io.LimitReader(file, (1<<20)+1))
	for scanner.Scan() {
		row := strings.TrimPrefix(scanner.Text(), "#HttpOnly_")
		fields := strings.Split(strings.TrimSpace(row), "\t")
		if len(fields) != 7 || strings.TrimPrefix(strings.ToLower(fields[0]), ".") != "instagram.com" {
			continue
		}
		if fields[5] == "ds_user_id" && instagramCookieIdentityPattern.MatchString(fields[6]) {
			identities[fields[6]] = struct{}{}
		}
		if fields[5] == "sessionid" && fields[6] != "" {
			expires, err := strconv.ParseInt(fields[4], 10, 64)
			if err != nil {
				return "", errors.New("Cookie session expiration invalid")
			}
			sessionSeen, sessionExpires = true, expires
		}
	}
	if err := scanner.Err(); err != nil {
		return "", err
	}
	if len(identities) != 1 || !sessionSeen || (sessionExpires != 0 && sessionExpires <= time.Now().Unix()) {
		return "", errors.New("Cookie must contain exactly one Instagram login identity and an unexpired session")
	}
	var identity string
	for value := range identities {
		identity = value
	}
	digest := sha256.Sum256([]byte(identity))
	return hex.EncodeToString(digest[:]), nil
}

func pathIsWithin(directory, path string) bool {
	relative, err := filepath.Rel(filepath.Clean(directory), filepath.Clean(path))
	return err == nil && (relative == "." || (relative != ".." && !strings.HasPrefix(relative, ".."+string(os.PathSeparator)) && !filepath.IsAbs(relative)))
}

func legacyUnixSeconds(value float64) int64 {
	if math.IsNaN(value) || math.IsInf(value, 0) || value <= 0 {
		return 0
	}
	return int64(value)
}

func isSHA256Hex(value string) bool {
	if len(value) != 64 {
		return false
	}
	_, err := hex.DecodeString(value)
	return err == nil && strings.ToLower(value) == value
}
