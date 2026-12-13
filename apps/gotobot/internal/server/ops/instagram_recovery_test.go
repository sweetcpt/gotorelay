package ops

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
)

type instagramRecoveryProbe struct {
	calls          int
	source         string
	previous, next int64
	verified       bool
	err            error
}

func (p *instagramRecoveryProbe) RecoverPool(ctx context.Context, previous, next int64, verified bool) error {
	return p.RecoverAccount(ctx, "", previous, next, verified)
}

func (p *instagramRecoveryProbe) RecoverAccount(_ context.Context, source string, previous, next int64, verified bool) error {
	p.calls++
	p.source, p.previous, p.next, p.verified = source, previous, next, verified
	return p.err
}

func TestInstagramRecoveryRequiresCSRFAndExplicitGeneration(t *testing.T) {
	d, mux, _, session, cookie := registryTestDashboard(t)
	probe := &instagramRecoveryProbe{}
	d.SetInstagramPoolRecovery(probe)

	const endpoint = "/api/instagram/recovery"
	body := []byte(`{"source":"fixture","previous_generation":1,"next_generation":2,"no_orphan_verified":true}`)
	res := httptest.NewRecorder()
	mux.ServeHTTP(res, adminRequest(http.MethodPost, endpoint, body, cookie))
	if res.Code != http.StatusUnauthorized || probe.calls != 0 {
		t.Fatalf("missing session status=%d calls=%d", res.Code, probe.calls)
	}
	makeRequest := func(body []byte) *http.Request {
		r := adminRequest(http.MethodPost, endpoint, body, cookie)
		r.AddCookie(session)
		return r
	}
	denied := makeRequest(body)
	denied.Header.Del("X-CSRF-Token")
	res = httptest.NewRecorder()
	mux.ServeHTTP(res, denied)
	if res.Code != http.StatusForbidden || probe.calls != 0 {
		t.Fatalf("missing CSRF status=%d calls=%d", res.Code, probe.calls)
	}
	for _, input := range []string{
		`{"previous_generation":1,"next_generation":2}`,
		`{"next_generation":2,"no_orphan_verified":true}`,
		`{"previous_generation":2,"next_generation":2,"no_orphan_verified":true}`,
	} {
		res = httptest.NewRecorder()
		mux.ServeHTTP(res, makeRequest([]byte(input)))
		if res.Code != http.StatusBadRequest || probe.calls != 0 {
			t.Fatalf("invalid input status=%d calls=%d", res.Code, probe.calls)
		}
	}
	res = httptest.NewRecorder()
	mux.ServeHTTP(res, makeRequest(body))
	if res.Code != http.StatusNoContent || probe.calls != 1 || probe.source != "fixture" ||
		probe.previous != 1 || probe.next != 2 || !probe.verified {
		t.Fatalf("account recovery status=%d probe=%+v", res.Code, probe)
	}
	audit := d.manager.Audit()
	if len(audit) == 0 || audit[0].Action != "instagram.recover.request" {
		t.Fatal("recovery request missing from audit")
	}
	probe.err = errors.New("private state error")
	res = httptest.NewRecorder()
	mux.ServeHTTP(res, makeRequest([]byte(`{"previous_generation":0,"next_generation":1,"no_orphan_verified":true}`)))
	if res.Code != http.StatusConflict || probe.calls != 2 || probe.source != "" {
		t.Fatalf("pool gate rejection status=%d probe=%+v", res.Code, probe)
	}
}
