package telegram

import (
	"errors"
	"fmt"

	"github.com/gotd/td/tgerr"

	"gotobot/internal/delivery"
)

type textNotSent struct{ cause error }

func (e textNotSent) Error() string { return e.cause.Error() }
func (e textNotSent) Unwrap() error { return e.cause }

// IsTextNotSent distinguishes a peer lookup failure from an ambiguous
// error returned after sending a message.
func IsTextNotSent(err error) bool {
	var failure textNotSent
	return errors.Is(err, ErrSenderNotReady) || errors.As(err, &failure)
}

// ClassifyPublishError is used only after a message publish RPC was invoked.
// Uploading bytes or resolving a peer happens earlier and stays safely retryable.
// Typed client-side RPC rejections prove that this request was not accepted;
// a timeout, server failure or untyped error does not provide that proof.
func ClassifyPublishError(err error) error {
	if err == nil || delivery.IsUncertain(err) {
		return err
	}
	if rpcErr, ok := tgerr.As(err); ok &&
		rpcErr.IsCodeOneOf(303, 400, 401, 403, 404, 406, 420) &&
		!rpcErr.IsType("RANDOM_ID_DUPLICATE") {
		return err
	}
	return delivery.NewUncertainError(fmt.Sprintf("Telegram publish receipt is unconfirmed; reconcile remote messages before retrying: %v", err))
}
