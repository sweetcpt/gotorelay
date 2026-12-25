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
	if l == nil {
		return fmt.Errorf("task ledger is not initialized")
	}
	// SQLite runtime ledger does not preload records into memory, so evidence
	// must be applied through a transactional record update. ExecutionSteps ride
	// along in the record payload, so the mutation persists across the update.
	if rt := l.sqliteRuntime(); rt != nil {
		_, err := rt.UpdateRuntimeRecord(id, func(record *Record) error {
			appendExecutionStep(record, step)
			return nil
		})
		return err
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	record, ok := l.records[id]
	if !ok {
		return fmt.Errorf("task missing while recording execution evidence")
	}
	previous := record
	appendExecutionStep(&record, step)
	l.records[id] = record
	if err := l.saveLocked(); err != nil {
		l.records[id] = previous
		return err
	}
	return nil
}

// appendExecutionStep keeps the rolling window bounded and updates the drop
// counter in one place shared by both ledger backends.
func appendExecutionStep(record *Record, step ExecutionStep) {
	start := max(0, len(record.ExecutionSteps)-MaxExecutionSteps+1)
	record.ExecutionSteps = append(append([]ExecutionStep(nil), record.ExecutionSteps[start:]...), step)
	record.ExecutionStepsDropped += start
}
