#!/usr/bin/env python3
"""Sync/verify optional local action schema from the actual fixture registry."""
import argparse
import copy
import json
from pathlib import Path
import re

ROOT = Path(__file__).resolve().parents[3]
WORKFLOWS = ROOT / "integrations/chatgpt/workflows"
PATHS = {
    "list_action_capabilities": ("GET", "actions/capabilities"),
    "preview_operation": ("POST", "actions/preview"),
    "prepare_operation": ("POST", "actions/prepare"),
    "execute_operation": ("POST", "actions/execute"),
    "get_operation": ("GET", "operation"),
    "list_operations": ("GET", "operations"),
}
TASK_TOOLS = {"retry_task", "redeliver_target", "resolve_task"}

def load(p):
    return json.loads(p.read_text(encoding="utf-8"))

def canonical_tools(registry):
    return {t["name"]: t for t in registry["tools"]}

def dump(obj):
    return json.dumps(obj, ensure_ascii=False, indent=2) + "\n"

def derive(registry):
    reads = canonical_tools(load(WORKFLOWS / "tools-list.json"))
    tools = canonical_tools(registry)
    assert len(reads) == 42 and len(tools) == 51
    assert set(tools) - set(reads) == set(PATHS) | TASK_TOOLS
    assert {n: tools[n] for n in reads} == reads, "read schema changed in action mode"
    policy = (ROOT / "apps/gotobot/internal/server/mcpaction/policy.go").read_text(encoding="utf-8")
    actions = []
    for name, scope, risk, direct in re.findall(r'^\s*"([^"]+)":\s*\{"[^"]+",\s*(Scope\w+),\s*(Risk\w+),\s*(?:nil|\[\]string\{[^}]*\}),\s*(true|false)\},', policy, re.M):
        actions.append({"action": name, "scope": {"ScopeTask":"write:tasks","ScopeRedeliver":"write:tasks:redeliver","ScopeResolve":"write:tasks:resolve","ScopeMonitor":"write:monitor","ScopeRecording":"write:recording","ScopeConfig":"write:config","ScopeProbe":"write:probe"}[scope], "risk": {"RiskManagement":"management","RiskDelivery":"may_deliver","RiskProbe":"probe"}[risk], "direct_allowed":direct=="true"})
    actions.sort(key=lambda a:a["action"])
    assert len(actions) == 27
    preview = tools["preview_operation"]["inputSchema"]
    assert set(preview["properties"]["action"]["enum"]) == {a["action"] for a in actions}
    expected_annotations = {"list_action_capabilities":True,"preview_operation":True,"get_operation":True,"list_operations":True,"prepare_operation":False,"execute_operation":False, **{name: False for name in TASK_TOOLS}}
    for n, readonly in expected_annotations.items():
        assert tools[n]["annotations"]["readOnlyHint"] is readonly, n
    result = {"default_mode":"read-only","opt_in":True,"read_tools":42,"action_tools":9,"action_count":27,"actions":actions,"registry_note":"Fixture-specific grant enums in action-tools-list.json; real configured grants may be narrower.","owner_approval":"Separate local owner credential. Never a model tool.","tools":{}}
    spec = {"openapi":"3.1.0","info":{"title":"GotoRelay local opt-in action API","version":"1.0.0","description":"Disabled by default. Separate local write and owner approval credentials. Exact server-side grants and HMAC plan validation; no generic request routes."},"servers":[{"url":"http://127.0.0.1:8767"}],"paths":{},"components":{"securitySchemes":{"WriteToken":{"type":"apiKey","in":"header","name":"X-MCP-Write-Token"},"OwnerToken":{"type":"apiKey","in":"header","name":"X-MCP-Owner-Approval-Token"}}}}
    def without_fixture(schema):
        schema = copy.deepcopy(schema)
        props = schema.get("properties", {})
        if "object" in props:
            props["object"].pop("enum",None)
            props["object"]["maxLength"]=160
        if "task_id" in props:
            props["task_id"].pop("enum",None)
            props["task_id"]["maxLength"]=160
        if "request" in props:
            props["request"]=without_fixture(props["request"])
        return schema
    def envelope(tool):
        properties=tool["outputSchema"]["properties"]
        return {"type":"object","required":["api_version","data","observed_at","freshness"],"properties":{"api_version":{"type":"string"},"data":properties["data"],"observed_at":{"type":"string"},"freshness":{"type":"string"}}}
    def operation(method, name, route, tool, owner=False):
        schema = without_fixture(tool["inputSchema"])
        op={"operationId":name,"description":tool["description"],"security":[{"OwnerToken" if owner else "WriteToken":[]}],"responses":{"200":{"description":"Actual safe operation result","content":{"application/json":{"schema":envelope(tool)}}},"default":{"description":"Fixed safe rejection/error envelope"}}}
        if method=="POST":
            op["requestBody"]={"required":True,"content":{"application/json":{"schema":schema}}}
        else:
            params=[]
            for k,v in schema.get("properties",{}).items():
                params.append({"name":"id" if k=="operation_id" else k,"in":"query","required":k in schema.get("required",[]),"schema":v})
            if params:op["parameters"]=params
        spec["paths"]["/api/mcp/v1/"+route]={method.lower():op}
    for n,(method,route) in PATHS.items():
        tool=tools[n]
        result["tools"][n]={"method":method,"path":"/api/mcp/v1/"+route,"read_only":expected_annotations[n],"input_schema":without_fixture(tool["inputSchema"]),"output_schema":tool["outputSchema"]}
        operation(method,n,route,tool)
    for n in sorted(TASK_TOOLS):
        tool=tools[n]
        result["tools"][n]={"method":"POST","path":"/api/mcp/v1/actions/prepare","read_only":False,"input_schema":without_fixture(tool["inputSchema"]),"output_schema":tool["outputSchema"]}
    operation("GET","owner_get_operation","owner/operation",tools["get_operation"],True)
    for verb in ("approve","reject"):
        tool=copy.deepcopy(tools["execute_operation"])
        tool["description"]="Trusted local owner only: "+verb+" exact persisted plan digest. This endpoint never executes work."
        operation("POST","owner_"+verb,"owner/"+verb,tool,True)
    return result,spec

def main():
    p=argparse.ArgumentParser()
    p.add_argument("capture",type=Path)
    p.add_argument("--refresh",action="store_true")
    args=p.parse_args()
    registry=load(args.capture)
    contract,spec=derive(registry)
    for path,data in [(WORKFLOWS/"action-tools-list.json",registry),(WORKFLOWS/"action-contract.json",contract),(ROOT/"apps/mcp/spec/gotobot-actions.yaml",spec)]:
        if args.refresh:
            path.write_text(dump(data),encoding="utf-8")
        else:
            assert load(path)==data, f"actual action schema differs: {path.name}"
    print("Verified optional registry: 51 tools (42 reads + 9 action tools); 27 actions; separate owner OpenAPI",flush=True)

if __name__=="__main__":
    main()
