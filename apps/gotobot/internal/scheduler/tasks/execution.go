package tasks

import (
	"fmt"

	"gotobot/internal/media/processrun"
)

const MaxExecutionSteps = 32

// ExecutionStep records an observed process without affecting queue or delivery state.
type ExecutionStep struct {
	processrun.Evidence
	Phase     string   `json:"phase"`
	Retry     int      `json:"retry"`
	Platform  Platform `json:"platform,omitempty"`
	TargetID  string   `json:"target_id,omitempty"`
	TargetTry int      `json:"target_attempt,omitempty"`
}

func (l *Ledger) AppendExecutionStep(id string, step ExecutionStep) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	record, ok := l.records[id]
	if !ok {
		return fmt.Errorf("task missing while recording execution evidence")
	}
	previous := record
	start := max(0, len(record.ExecutionSteps)-MaxExecutionSteps+1)
	record.ExecutionSteps = append(append([]ExecutionStep(nil), record.ExecutionSteps[start:]...), step)
	record.ExecutionStepsDropped += start
	l.records[id] = record
	if err := l.saveLocked(); err != nil {
		l.records[id] = previous
		return err
	}
	return nil
}
