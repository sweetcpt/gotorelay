package delivery

import (
	"context"
	"testing"
	"time"
)

func TestCommandContextAddsDeadline(t *testing.T) {
	const timeout = 2 * time.Hour
	before := time.Now().Add(timeout)
	ctx, cancel := commandContext(context.Background(), timeout)
	defer cancel()
	deadline, ok := ctx.Deadline()
	if !ok {
		t.Fatal("command context has no deadline")
	}
	if deadline.Before(before.Add(-time.Second)) || deadline.After(time.Now().Add(timeout+time.Second)) {
		t.Fatalf("deadline %s is outside expected range", deadline)
	}
}

func TestCommandContextZeroKeepsParentWithoutDeadline(t *testing.T) {
	ctx, cancel := commandContext(context.Background(), 0)
	defer cancel()
	if _, ok := ctx.Deadline(); ok {
		t.Fatal("zero timeout unexpectedly added a deadline")
	}
}

func TestUploaderConstructorsKeepBackwardCompatibility(t *testing.T) {
	biliup := NewBiliupUploader("biliup", "accounts", 0)
	if biliup.DefaultTID != 171 || biliup.CommandTimeout != 0 {
		t.Fatalf("legacy biliup constructor = %#v", biliup)
	}
	timedBiliup := NewBiliupUploaderWithTimeout("biliup", "accounts", 23, 3*time.Hour)
	if timedBiliup.DefaultTID != 23 || timedBiliup.CommandTimeout != 3*time.Hour {
		t.Fatalf("timed biliup constructor = %#v", timedBiliup)
	}

	acfun := NewAcfunUploader("python", "upload.py", "accounts", 0)
	if acfun.ChannelID != 110 || acfun.CommandTimeout != 0 {
		t.Fatalf("legacy AcFun constructor = %#v", acfun)
	}
	timedAcfun := NewAcfunUploaderWithTimeout("python", "upload.py", "accounts", 63, 4*time.Hour)
	if timedAcfun.ChannelID != 63 || timedAcfun.CommandTimeout != 4*time.Hour {
		t.Fatalf("timed AcFun constructor = %#v", timedAcfun)
	}
}
