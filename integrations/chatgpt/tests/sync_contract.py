#!/usr/bin/env python3
"""Sync portable plugin contract and machine API spec from a real tools/list capture.

No network, production access or tool invention. Run after TestRealBusinessE2E.
"""
from __future__ import annotations
import json
import sys
from pathlib import Path

ROOT = Path(__file__).resolve().parents[3]
MCP = ROOT / "apps/mcp"
PLUGIN = ROOT / "integrations/chatgpt"

CORE = {
    "get_system_status": ("/api/mcp/v1/health", "read:status", "status"),
    "list_tasks": ("/api/mcp/v1/tasks", "read:tasks", "tasks"),
    "get_task": ("/api/mcp/v1/tasks/{id}", "read:tasks", "task"),
    "get_delivery_receipts": ("/api/mcp/v1/tasks/{id}/receipts", "read:tasks", "receipts"),
    "get_media_info": ("/api/mcp/v1/tasks/{id}/media", "read:tasks", "media"),
    "get_task_overview": ("/api/mcp/v1/overview", "read:status", "overview"),
}

def dump(path, value, *, compact=False):
    path.write_text(json.dumps(value, ensure_ascii=False, sort_keys=True,
                               separators=(",", ":") if compact else None,
                               indent=None if compact else 2) + "\n", encoding="utf-8")

def main(capture: Path):
    actual = json.loads(capture.read_text(encoding="utf-8"))
    manifest = json.loads((MCP / "domain-contract.json").read_text(encoding="utf-8"))
    tools = {t["name"]: t for t in actual["tools"]}
    mapping = dict(CORE)
    mapping.update({m["name"]: (m["route"], m["scope"], "data") for m in manifest})
    assert set(tools) == set(mapping), "tools/list differs from approved contract"
    for t in tools.values():
        assert t["annotations"]["readOnlyHint"] is True
        assert t["inputSchema"]["additionalProperties"] is False
        assert "outputSchema" in t
    dump(PLUGIN / "workflows/tools-list.json", actual, compact=True)
    old = json.loads((PLUGIN / "workflows/contracts.json").read_text(encoding="utf-8"))
    contract = {
        "version": "1.0.0-local-readonly",
        "status": "verified-local-read-only",
        "source": "TestRealBusinessE2E: real isolated stores, stdio + authenticated Streamable HTTP",
        "allowed_tools": sorted(tools),
        "tools": {},
        "workflows": {
            "health-probe": {"doc": "health-probe.md", "calls": [{"tool": "get_system_status"}, {"tool": "get_system_overview"}, {"tool": "get_resource_summary"}], "required_caveats": ["不代表整机"]},
            "task-lookup": {"doc": "task-lookup.md", "calls": [{"tool": x} for x in ("list_tasks","get_task","get_delivery_receipts","get_media_info")], "required_caveats": ["需对账"]},
        },
        "fixtures": old.get("fixtures", {}),
        "host_installation": "not tested",
    }
    if "result" in contract["fixtures"].get("health_ok", {}):
        contract["fixtures"]["health_ok"]["status"] = contract["fixtures"]["health_ok"].pop("result")
    paths = {}
    components = {}
    for name, (route, scope, output_key) in sorted(mapping.items()):
        t = tools[name]
        input_schema = t["inputSchema"]
        output_schema = t["outputSchema"]["properties"][output_key]
        fields = sorted(output_schema.get("properties", {}))
        contract["tools"][name] = {
            "upstream": "GET " + route, "scope": scope,
            "input_fields": sorted(input_schema.get("properties", {})),
            "result_fields": fields, "output_key": output_key,
            "annotations": t["annotations"],
        }
        props = input_schema.get("properties", {})
        required = set(input_schema.get("required", []))
        params = []
        for field, schema in props.items():
            path_param = field == "task_id" and "{id}" in route
            params.append({"name": "id" if path_param else field, "in": "path" if path_param else "query",
                           "required": path_param or field in required, "schema": schema})
        # The adapter status is intentionally derived from raw health + envelope.
        if name == "get_system_status":
            output_schema = {"type": "object", "properties": {"ok": {"type": "boolean"}}, "required": ["ok"]}
        elif name in CORE:
            # Adapter copies envelope metadata into the typed tool result.
            output_schema = json.loads(json.dumps(output_schema))
            adapter_only = {"freshness"} if name == "get_task_overview" else {"freshness", "observed_at"}
            for field in adapter_only:
                output_schema.get("properties", {}).pop(field, None)
            if "required" in output_schema:
                output_schema["required"] = [f for f in output_schema["required"] if f not in adapter_only]
        components[name] = {"type": "object", "required": ["api_version","data","observed_at","freshness"],
                            "properties": {"api_version":{"const":"mcp-v1"}, "data":output_schema,
                                           "observed_at":{"type":"string","format":"date-time"},
                                           "freshness":{"enum":["current","stale","unknown"]}}}
        responses = {"200": {"description":"Typed safe read envelope", "content":{"application/json":{"schema":{"$ref":"#/components/schemas/"+name}}}}}
        for code in ("400","401","403","404","405","429","503"):
            responses[code] = {"description": "Rejected or unavailable; fixed error envelope", "content":{"application/json":{"schema":{"$ref":"#/components/schemas/ErrorEnvelope"}}}}
        paths[route] = {"get":{"operationId":name,"summary":t["description"],"parameters":params,
                               "x-mcp":True,"x-mcp-tool-name":name,"x-required-scope":scope,"responses":responses}}
    components["ErrorEnvelope"] = {"type":"object","required":["api_version","error"],"properties":{"api_version":{"const":"mcp-v1"},"error":{"type":"object","required":["code","message","retriable"],"properties":{"code":{"type":"string"},"message":{"type":"string"},"retriable":{"type":"boolean"}}}}}
    spec = {"openapi":"3.1.0","info":{"title":"GotoBot dedicated read API","version":"1.0.0","description":"Generated from verified local MCP schemas and explicit machine API mapping. No writes; no generic HTTP tool."},
            "servers":[{"url":"http://127.0.0.1:8767"}],
            "security":[{"MCPToken":[]}],"paths":paths,
            "components":{"securitySchemes":{"MCPToken":{"type":"apiKey","in":"header","name":"X-MCP-Token"}},"schemas":components}}
    dump(PLUGIN / "workflows/contracts.json", contract)
    dump(MCP / "spec/gotobot-curated.yaml", spec)
    print(f"synced {len(tools)} real tools and {len(paths)} dedicated GET paths")

if __name__ == "__main__":
    if len(sys.argv)!=2:
        raise SystemExit("usage: sync_contract.py <captured-tools-list.json>")
    main(Path(sys.argv[1]))
