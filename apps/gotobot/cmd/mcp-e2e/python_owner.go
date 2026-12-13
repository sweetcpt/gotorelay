package main

import (
	"context"
	"encoding/json"
	"gotobot/internal/server/api"
	"gotobot/internal/server/mcpaction"
	"gotobot/internal/server/mcpapi"
	"gotobot/internal/server/ops"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"time"
)

func wirePythonFixture(root string, d *ops.Dashboard, registry *ops.SourceRegistry, a *api.Server, p *mcpapi.LedgerProvider, grants []mcpaction.Grant) ([]mcpaction.Grant, func()) {
	const secret = "fixture-python-control-key-only-123456789"
	dir := filepath.Join(root, "real-python-owner")
	control := must(ops.NewPythonMonitorControl(ops.PythonMonitorControlConfig{Enabled: true, Directory: dir, Owner: "idol-monitor", HMACKey: secret, RequestTTL: 2 * time.Minute, ResultWait: 5 * time.Second}))
	d.SetMCPPythonControl(control)
	a.SetMCPPythonForwardValidator(secret, p.ValidatePythonForward)
	sources := []map[string]string{}
	aliases := []string{}
	for _, v := range []ops.Source{
		{Platform: "x", AccountID: "py_fixture", TargetURL: "https://x.com/py_fixture", DisplayName: "Python X", Enabled: true},
		{Platform: "instagram", AccountID: "py_fixture", TargetURL: "https://www.instagram.com/py_fixture/", DisplayName: "Python IG", Enabled: true},
		{Platform: "youtube", AccountID: "UCabcdefghijklmno1234567", TargetURL: "https://www.youtube.com/channel/UCabcdefghijklmno1234567", DisplayName: "Python YT", Enabled: true},
	} {
		s := must(registry.Create(v))
		must(registry.SetState(s.ID, ops.SourceStateApplied))
		sources = append(sources, map[string]string{"platform": s.Platform, "account_id": s.AccountID, "source_id": s.ID})
		aliases = append(aliases, fixtureAlias("src_", s.ID))
	}
	for i := range grants {
		if grants[i].Action == "run_collector" {
			grants[i].Objects = append(grants[i].Objects, aliases...)
			grants[i].Related = append(grants[i].Related, "stories", "feed_reels")
		}
	}
	srv := httptest.NewServer(a.Handler())
	python := os.Getenv("MCP_FIXTURE_PYTHON")
	script := os.Getenv("MCP_PYTHON_OWNER_FIXTURE")
	if python == "" || script == "" {
		panic("isolated fixture Python paths required")
	}
	data := must(json.Marshal(sources))
	ctx, cancel := context.WithCancel(context.Background())
	cmd := exec.CommandContext(ctx, python, "-B", script, dir, srv.URL+"/forward", string(data))
	cmd.Env = append(os.Environ(), "GOTORELAY_TEST_CONTROL_KEY="+secret)
	cmd.Stdout = os.Stderr
	cmd.Stderr = os.Stderr
	check(cmd.Start())
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	deadline := time.Now().Add(12 * time.Second)
	for {
		if _, err := os.Stat(filepath.Join(dir, "status.json")); err == nil {
			break
		}
		select {
		case err := <-done:
			panic(err)
		default:
		}
		if time.Now().After(deadline) {
			cancel()
			srv.Close()
			panic("owner heartbeat timed out")
		}
		time.Sleep(20 * time.Millisecond)
	}
	return grants, func() { cancel(); <-done; srv.Close() }
}
