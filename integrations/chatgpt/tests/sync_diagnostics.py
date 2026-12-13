#!/usr/bin/env python3
"""Verify optional diagnostic/release schemas against actual dual-transport registry."""
import argparse
import json
from pathlib import Path

ROOT=Path(__file__).resolve().parents[3]
WORKFLOWS=ROOT/"integrations/chatgpt/workflows"
ROUTES={
 "list_log_sources":("read:diagnostics","diagnostics/sources"),
 "query_logs":("read:diagnostics","diagnostics/logs"),
 "get_error_summary":("read:diagnostics","diagnostics/errors"),
 "diagnose_task":("read:diagnostics","diagnostics/task"),
 "diagnose_source":("read:diagnostics","diagnostics/source"),
 "diagnose_operation":("read:diagnostics","diagnostics/operation"),
 "get_component_versions":("read:release","release/components"),
 "get_release_status":("read:release","release/status"),
}
def load(p):return json.loads(p.read_text(encoding="utf-8"))
def tools(r):return {t["name"]:t for t in r["tools"]}
def main():
 p=argparse.ArgumentParser();p.add_argument("capture",type=Path);p.add_argument("--refresh",action="store_true");a=p.parse_args()
 registry=load(a.capture);actual=tools(registry);baseline=tools(load(WORKFLOWS/"action-tools-list.json"))
 assert len(baseline)==51
 assert len(actual)==59 and set(actual)-set(baseline)==set(ROUTES)
 # The fixture's action input schema includes deployment-specific object
 # aliases, which need not equal the baseline fixture. All other old tools
 # must remain exactly identical.
 for n in baseline:
  if n not in ("preview_operation","prepare_operation","retry_task","redeliver_target","resolve_task"):assert actual[n]==baseline[n],n
 result={"default":"disabled unless exact read scope granted","baseline_tools":51,"optional_tools":len(ROUTES),"tools":{}}
 for name,(scope,route) in ROUTES.items():
  t=actual[name];assert t["annotations"]["readOnlyHint"] is True
  result["tools"][name]={"method":"GET","path":"/api/mcp/v1/"+route,"scope":scope,"input_schema":t["inputSchema"],"output_schema":t["outputSchema"]}
 for path,data in ((WORKFLOWS/"diagnostic-tools-list.json",registry),(WORKFLOWS/"diagnostic-contract.json",result)):
  if a.refresh:path.write_text(json.dumps(data,ensure_ascii=False,indent=2)+"\n",encoding="utf-8")
  else:assert load(path)==data,str(path)
 print("Verified actual 59-tool registry: 51 baseline, 8 scoped diagnostic/release reads",flush=True)
if __name__=="__main__":main()
