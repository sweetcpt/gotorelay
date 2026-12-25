package collectors

import (
	"errors"
	"testing"
)

type fakeSafeDetailer struct{}

func (fakeSafeDetailer) Error() string      { return "boom" }
func (fakeSafeDetailer) SafeDetail() string { return "stage=discovery kind=rate_limited status=429" }

func TestFailureDetailPrefersSafeDetailer(t *testing.T) {
	if got := failureDetail(fakeSafeDetailer{}); got != "stage=discovery kind=rate_limited status=429" {
		t.Fatalf("failureDetail = %q", got)
	}
}

func TestFailureDetailFromCollectorErrorStatus(t *testing.T) {
	ce := &CollectorError{StatusCode: 403, Err: errors.New("denied")}
	if got := failureDetail(ce); got != "stage=poll code=http_403 status=403" {
		t.Fatalf("failureDetail = %q", got)
	}
	if got := failureDetail(nil); got != "" {
		t.Fatalf("nil failureDetail = %q, want empty", got)
	}
}
