#!/usr/bin/env python3
"""Offline full integration gate, from a fresh worktree with Go and validator deps.

Setup once: python -m pip install jsonschema==4.26.0 skills-ref==0.1.1
Also install services/monitor/requirements.txt and requirements-scoped-media.txt.
Or set MCP_VALIDATOR_PYTHON to an existing Python containing both validators.
No production configuration, service, credential or network call is used.
"""
from __future__ import annotations
import argparse
import hashlib
import json
import os
from pathlib import Path
import subprocess
import sys
import tempfile
import time

ROOT = Path(__file__).resolve().parents[3]
HERE = Path(__file__).resolve().parent

def run(args, cwd=ROOT, env=None):
    started = time.monotonic()
    print("+", " ".join(str(a) for a in args), flush=True)
    result = subprocess.run([str(a) for a in args], cwd=cwd, env=env, timeout=1200)
    print(f"EXIT={result.returncode} elapsed={time.monotonic()-started:.2f}s", flush=True)
    result.check_returncode()

def main():
    ap=argparse.ArgumentParser()
    ap.add_argument("--refresh-contract", action="store_true", help="explicitly update contracts from real registry")
    args=ap.parse_args()
    env = os.environ.copy()
    # Isolate configuration from the parent environment. Only fixture values
    # can reach the actual adapter; no test starts the GotoBot main binary.
    for k in list(env):
        if k.startswith("GOTORELAY_MCP_") or k in {"MCP_ADAPTER_EXE","MCP_FIXTURE_EXE","MCP_SCHEMA_OUT","MCP_ACTION_SCHEMA_OUT","MCP_DIAGNOSTIC_SCHEMA_OUT","MCP_FAULT_EVIDENCE_OUT"}:
            env.pop(k)
    env.update({"PYTHONUTF8":"1"})
    validator=env.get("MCP_VALIDATOR_PYTHON",sys.executable)
    schema_dir=HERE/"schemas"
    for name,sha in {
        "plugin.schema.json":"0a4aad95ce337878ad38802ebf0daa3fde76abe3f65400c86bcbb1ec0b3ab883",
        "mcp.schema.json":"6539175bfcdf43085855183e86da40ea94b166547a72b47ae9a0a390516d3acb",
    }.items():
        assert hashlib.sha256((schema_dir/name).read_bytes()).hexdigest()==sha, name
    env["MCP005_SCHEMA_DIR"]=str(schema_dir)
    with tempfile.TemporaryDirectory(prefix="gotorelay-acceptance-") as temp:
        tmp=Path(temp).resolve()
        env.update(TMP=str(tmp),TEMP=str(tmp),TMPDIR=str(tmp))
        ext=".exe" if os.name=="nt" else ""
        bot=ROOT/"apps/gotobot"; adapter=ROOT/"apps/mcp"
        fixture=tmp/("fixture"+ext); binary=tmp/("gotorelay-mcp"+ext)
        capture=tmp/"tools-list.json"
        action_capture=tmp/"action-tools-list.json"
        diagnostic_capture=tmp/"diagnostic-tools-list.json"
        run(["go","build","-mod=readonly","-o",tmp/("gotobot-dev"+ext),"./cmd/gotobot"],bot,env)
        run(["go","build","-mod=readonly","-o",fixture,"./cmd/mcp-e2e"],bot,env)
        run(["go","build","-mod=readonly","-o",binary,"./cmd/gotorelay-mcp"],adapter,env)
        env.update(MCP_FIXTURE_PYTHON=sys.executable,MCP_PYTHON_OWNER_FIXTURE=str(ROOT/"services/monitor/mcp_e2e_python_owner.py"),MCP_FIXTURE_EXE=str(fixture),MCP_ADAPTER_EXE=str(binary),MCP_SCHEMA_OUT=str(capture),MCP_ACTION_SCHEMA_OUT=str(action_capture),MCP_DIAGNOSTIC_SCHEMA_OUT=str(diagnostic_capture))
        run(["go","test","-mod=readonly","./...","-count=1"],bot,env)
        run(["go","vet","-mod=readonly","./..."],bot,env)
        run(["go","test","-mod=readonly","./...","-count=1"],adapter,env)
        run(["go","vet","-mod=readonly","./..."],adapter,env)
        assert capture.is_file(), "real E2E did not capture tools/list"
        if args.refresh_contract:
            run([sys.executable,HERE/"sync_contract.py",capture],env=env)
        expected=json.loads((ROOT/"integrations/chatgpt/workflows/tools-list.json").read_text(encoding="utf-8"))
        actual=json.loads(capture.read_text(encoding="utf-8"))
        assert expected==actual, "runtime tools/list differs from committed plugin schema"
        print(f"Verified real registry: {len(actual['tools'])} tools",flush=True)
        assert action_capture.is_file(), "real action E2E did not capture tools/list"
        run([sys.executable,HERE/"sync_actions.py",action_capture]+(["--refresh"] if args.refresh_contract else []),env=env)
        assert diagnostic_capture.is_file(), "real diagnostic E2E did not capture tools/list"
        run([sys.executable,HERE/"sync_diagnostics.py",diagnostic_capture]+(["--refresh"] if args.refresh_contract else []),env=env)
        run([sys.executable,"-B","-m","unittest","discover","-s",ROOT/"services/monitor","-p","test_*.py"],env=env)
        run([sys.executable,"-B","-m","unittest","deploy.test_release_offline","-v"],env=env)
        run([sys.executable,"-c","from pathlib import Path; compile(Path('integrations/chatgpt/owner_approval.py').read_text(encoding='utf-8'),'owner_approval.py','exec')"],env=env)
        run(["go","test","-mod=readonly","./...","-count=1"],adapter/"poc",env)
        run([sys.executable,HERE/"validate_plugin.py"],env=env)
        run([validator,HERE/"validate_official.py"],env=env)
        # Official reference validator API; no substitute hand-written validator.
        for skill in sorted((ROOT/"integrations/chatgpt/skills").iterdir()):
            if skill.is_dir():
                run([validator,"-c","import sys; from pathlib import Path; from skills_ref import validate; errors=validate(Path(sys.argv[1])); print(errors); sys.exit(bool(errors))",skill],env=env)
        run([sys.executable,HERE/"stdio_contract_probe.py"],env=env)
    print("ACCEPTANCE PASS: full local query/action/diagnostic integration, offline SDK and release checks; temp artifacts cleaned",flush=True)

if __name__=="__main__":
    main()
