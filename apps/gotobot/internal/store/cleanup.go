package store

import "context"

// CanCleanup is an advisory snapshot, not authorization to delete a file.
// The eventual janitor must coordinate concurrent task creation and filesystem
// ownership checks before deleting; a query cannot close that race on its own.
func (s *Store) CanCleanup(ctx context.Context, taskID, path string, now int64) (bool, error) {
	var eligible bool
	err := s.read.QueryRowContext(ctx, `
SELECT EXISTS (
 SELECT 1 FROM tasks t JOIN task_artifacts a ON a.task_id=t.id
 WHERE t.id=? AND a.file_path=? AND a.managed_by_bot=1 AND a.cleaned_at=0
 AND t.cleanup_after>0 AND t.cleanup_after<=?
 AND EXISTS (SELECT 1 FROM task_deliveries d WHERE d.task_id=t.id)
 AND NOT EXISTS (SELECT 1 FROM task_deliveries d WHERE d.task_id=t.id AND `+invalidReceiptSQL+`)
 AND NOT EXISTS (SELECT 1 FROM task_artifacts other WHERE other.file_path=a.file_path AND other.task_id<>t.id AND other.cleaned_at=0)
)`, taskID, path, now).Scan(&eligible)
	return eligible, err
}
