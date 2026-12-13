package download

import (
	"gotobot/internal/media"

	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"strings"
	"time"

	"gotobot/internal/security/cookiepool"
)

const instagramSessionStateVersion = 1

type instagramSessionState struct {
	Version              int     `json:"version"`
	SessionID            string  `json:"session_id"`
	Status               string  `json:"status"`
	Reason               string  `json:"reason"`
	PausedAt             string  `json:"paused_at"`
	NextRequestNotBefore float64 `json:"next_request_not_before"`
	ResumeGeneration     int     `json:"resume_generation"`
}

type instagramSessionGate struct {
	stateFile        string
	lockDir          string
	sessionID        string
	resumeGeneration int
	requestSleepMin  time.Duration
	requestSleepMax  time.Duration
}

func newInstagramSessionGate(stateFile, sessionID string, resumeGeneration int, sleepMin, sleepMax time.Duration) (*instagramSessionGate, error) {
	stateFile = strings.TrimSpace(stateFile)
	sessionID = strings.TrimSpace(sessionID)
	if stateFile == "" && sessionID == "" {
		return nil, nil
	}
	if stateFile == "" || sessionID == "" {
		return nil, errors.New("instagram session gate requires both state file and session id")
	}
	if resumeGeneration < 0 {
		return nil, errors.New("instagram session resume generation must not be negative")
	}
	if !filepath.IsAbs(stateFile) {
		return nil, errors.New("instagram session state file must be absolute")
	}
	if sleepMin <= 0 {
		sleepMin = 30 * time.Second
	}
	if sleepMax <= 0 {
		sleepMax = 60 * time.Second
	}
	if sleepMax < sleepMin {
		return nil, errors.New("instagram request sleep max must be >= min")
	}
	g := &instagramSessionGate{
		stateFile:        filepath.Clean(stateFile),
		lockDir:          filepath.Clean(stateFile) + ".lock",
		sessionID:        sessionID,
		resumeGeneration: resumeGeneration,
		requestSleepMin:  sleepMin,
		requestSleepMax:  sleepMax,
	}
	if err := os.MkdirAll(filepath.Dir(g.stateFile), 0o700); err != nil {
		return nil, fmt.Errorf("create instagram session state directory: %w", err)
	}
	return g, nil
}

func (g *instagramSessionGate) initialState() instagramSessionState {
	return instagramSessionState{
		Version:          instagramSessionStateVersion,
		SessionID:        g.sessionID,
		Status:           "ready",
		ResumeGeneration: g.resumeGeneration,
	}
}

func (g *instagramSessionGate) readState() (instagramSessionState, error) {
	if g == nil {
		return instagramSessionState{}, nil
	}
	raw, err := media.ReadBoundedFile(g.stateFile, media.MaxMetadataFileBytes)
	if errors.Is(err, os.ErrNotExist) {
		return g.initialState(), nil
	}
	if err != nil {
		return instagramSessionState{}, fmt.Errorf("read instagram session state: %w", err)
	}
	var state instagramSessionState
	if err := json.Unmarshal(raw, &state); err != nil {
		return instagramSessionState{}, errors.New("instagram session state is unreadable")
	}
	if state.Version != instagramSessionStateVersion || strings.TrimSpace(state.SessionID) != g.sessionID {
		return instagramSessionState{}, errors.New("instagram session state identity/version mismatch")
	}
	if state.Status != "ready" && state.Status != "paused" {
		return instagramSessionState{}, errors.New("instagram session state status is invalid")
	}
	return state, nil
}

func (g *instagramSessionGate) writeState(state instagramSessionState) error {
	raw, err := json.Marshal(state)
	if err != nil {
		return err
	}
	tmp := g.stateFile + ".tmp"
	file, err := os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	writeErr := error(nil)
	if _, err := file.Write(raw); err != nil {
		writeErr = err
	} else if err := file.Sync(); err != nil {
		writeErr = err
	}
	if err := file.Close(); writeErr == nil && err != nil {
		writeErr = err
	}
	if writeErr != nil {
		_ = os.Remove(tmp)
		return writeErr
	}
	return os.Rename(tmp, g.stateFile)
}

func (g *instagramSessionGate) acquire(ctx context.Context) error {
	if g == nil {
		return nil
	}
	lockDeadline := time.Now().Add(15 * time.Minute)
	for {
		if err := os.Mkdir(g.lockDir, 0o700); err == nil {
			break
		} else if !errors.Is(err, os.ErrExist) {
			return fmt.Errorf("create instagram session lock: %w", err)
		}
		if time.Now().After(lockDeadline) {
			return errors.New("instagram session lock remained busy for 15 minutes; manual inspection required")
		}
		timer := time.NewTimer(2 * time.Second)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
	state, err := g.readState()
	if err != nil {
		g.release()
		return err
	}
	if g.resumeGeneration < state.ResumeGeneration {
		g.release()
		return errors.New("instagram session resume generation is older than persisted state")
	}
	if state.Status == "paused" {
		if g.resumeGeneration <= state.ResumeGeneration {
			g.release()
			return errors.New("instagram session is paused and requires explicit manual recovery")
		}
		state.Status = "ready"
		state.Reason = ""
		state.PausedAt = ""
		state.NextRequestNotBefore = 0
		state.ResumeGeneration = g.resumeGeneration
		if err := g.writeState(state); err != nil {
			g.release()
			return err
		}
	} else if g.resumeGeneration > state.ResumeGeneration {
		state.ResumeGeneration = g.resumeGeneration
		if err := g.writeState(state); err != nil {
			g.release()
			return err
		}
	} else if _, err := os.Stat(g.stateFile); errors.Is(err, os.ErrNotExist) {
		if err := g.writeState(state); err != nil {
			g.release()
			return err
		}
	}
	wait := time.Until(time.Unix(0, int64(state.NextRequestNotBefore*float64(time.Second))))
	if wait <= 0 {
		return nil
	}
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		g.release()
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func (g *instagramSessionGate) complete() error {
	if g == nil {
		return nil
	}
	state, err := g.readState()
	if err != nil {
		return err
	}
	if state.Status != "ready" {
		return nil
	}
	span := g.requestSleepMax - g.requestSleepMin
	delay := g.requestSleepMin
	if span > 0 {
		delay += time.Duration(rand.Int63n(int64(span) + 1))
	}
	state.NextRequestNotBefore = float64(time.Now().Add(delay).UnixNano()) / float64(time.Second)
	return g.writeState(state)
}

func (g *instagramSessionGate) pause(outcome string) error {
	if g == nil {
		return nil
	}
	outcome = strings.TrimSpace(outcome)
	switch outcome {
	case cookiepool.OutcomeRateLimited, cookiepool.OutcomeAuthRequired, cookiepool.OutcomeRiskStop, cookiepool.OutcomeSourceChanged:
	default:
		return nil
	}
	state, err := g.readState()
	if err != nil {
		return err
	}
	state.Status = "paused"
	state.Reason = outcome
	state.PausedAt = time.Now().UTC().Format(time.RFC3339Nano)
	state.NextRequestNotBefore = 0
	return g.writeState(state)
}

func (g *instagramSessionGate) release() {
	if g == nil {
		return
	}
	_ = os.Remove(g.lockDir)
}
