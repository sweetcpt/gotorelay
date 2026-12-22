#!/usr/bin/env python3
"""Independent real stdio protocol probe using the same isolated Go stores."""
from __future__ import annotations
import json
import os
from pathlib import Path
import queue
import subprocess
import threading

def reader(stream, q):
    for line in stream:
        q.put(line)
    q.put(None)

def line(q):
    value=q.get(timeout=30)
    assert value is not None, "process exited unexpectedly"
    return value

def finish(p):
    if p.stdin and not p.stdin.closed:
        p.stdin.close()
    try:
        code=p.wait(timeout=10)
    except subprocess.TimeoutExpired:
        p.kill()
        p.wait()
        raise
    assert code==0, f"process exit={code}"

def main():
    fixture=os.environ["MCP_FIXTURE_EXE"]
    adapter=os.environ["MCP_ADAPTER_EXE"]
    f=subprocess.Popen([fixture],stdin=subprocess.PIPE,stdout=subprocess.PIPE,text=True,encoding="utf-8")
    try:
        fq=queue.Queue()
        threading.Thread(target=reader,args=(f.stdout,fq),daemon=True).start()
        origin=line(fq).split()[0]
        env=os.environ.copy()
        env.update(GOTORELAY_MCP_API_ORIGIN=origin,GOTORELAY_MCP_TOKEN="fixture-auth-only-not-production-0123456789")
        a=subprocess.Popen([adapter,"-transport=stdio"],stdin=subprocess.PIPE,stdout=subprocess.PIPE,text=True,encoding="utf-8",env=env)
        try:
            q=queue.Queue()
            threading.Thread(target=reader,args=(a.stdout,q),daemon=True).start()
            i=0
            def send(method,params,request=True):
                nonlocal i
                msg={"jsonrpc":"2.0","method":method,"params":params}
                if request:
                    i+=1
                    msg["id"]=i
                a.stdin.write(json.dumps(msg)+"\n")
                a.stdin.flush()
                if not request:
                    return
                while True:
                    r=json.loads(line(q))
                    if r.get("id")==i:
                        return r
            init=send("initialize",{"protocolVersion":"2025-11-25","capabilities":{},"clientInfo":{"name":"portable-plugin-probe","version":"1"}})
            assert "result" in init,init
            send("notifications/initialized",{},False)
            got=send("tools/list",{})["result"]["tools"]
            expected_names={t["name"] for t in json.loads((Path(__file__).resolve().parents[1]/"workflows/tools-list.json").read_text(encoding="utf-8"))["tools"]}
            got_names={t["name"] for t in got}
            assert got_names==expected_names and len(got)==6, f"actual stdio tool set mismatch: {sorted(got_names)}"
            for name,args,expect_err in [
                ("relay_overview",{"view":"health"},False),
                ("relay_tasks",{"view":"detail","task_id":"fixture-001"},False),
                ("relay_monitor",{"view":"person","person_alias":"absent"},True),
            ]:
                result=send("tools/call",{"name":name,"arguments":args})["result"]
                assert bool(result.get("isError",False))==expect_err,result
                assert "fixture-secret-marker" not in json.dumps(result)
            invalid=send("tools/call",{"name":"http_request","arguments":{}})
            assert "error" in invalid or invalid["result"].get("isError"),invalid
            print("stdio probe PASS:",init["result"]["protocolVersion"],len(got),"tools; actual calls and rejection")
        finally:
            finish(a)
    finally:
        finish(f)

if __name__=="__main__":
    main()
