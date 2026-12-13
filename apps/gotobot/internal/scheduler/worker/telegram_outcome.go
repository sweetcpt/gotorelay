package worker

import (
	"fmt"

	deliveryruntime "gotobot/internal/delivery"
)

// A target-level retry must never replay an earlier accepted sub-operation.
// The persisted uploading state also makes a crash in these loops uncertain on
// startup. This deliberately blocks the target rather than guessing a resume
// point without durable per-message receipts.
func partialTelegramError(err error, published bool) error {
	if err == nil || !published || deliveryruntime.IsUncertain(err) {
		return err
	}
	return deliveryruntime.NewUncertainError(fmt.Sprintf("Telegram delivery was partially published; reconcile remote messages before retrying: %v", err))
}
