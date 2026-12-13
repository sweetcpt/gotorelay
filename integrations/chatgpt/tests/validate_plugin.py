#!/usr/bin/env python3
"""GotoRelay 插件包的自制一致性检查（NOT an official validator）。

只用 Python 标准库；不联网、不启动服务、不访问生产数据。
本脚本检查本包内部一致性：manifest 基本结构、skills/ 与 drafts/ 目录隔离、
SKILL.md frontmatter、工作流契约、合成 fixture 的安全摘要、UI 设计字段。
它不是官方 schema validator，也不是官方 Agent Skills validator；这两项由
tests/validate_official.py 与 agentskills CLI 单独执行并记录在 HANDOFF.md。
不能证明 Host 实际安装成功。
"""

from __future__ import annotations

import json
import re
import sys
from pathlib import Path

ROOT = Path(__file__).resolve().parents[1]
FROZEN_TOOLS = {t["name"] for t in json.loads((ROOT / "workflows/tools-list.json").read_text(encoding="utf-8"))["tools"]}
EXECUTABLE_SKILLS = {"gotorelay-media", "gotorelay-operations", "gotorelay-monitor", "gotorelay-recording"}
PENDING_SKILLS = set()
NAME_RE = re.compile(r"^[a-z0-9]+(?:-[a-z0-9]+)*$")
PLUGIN_KEYS = {
    "$schema", "name", "version", "description", "author", "homepage",
    "repository", "license", "keywords", "extensions",
}
TRANSPORTS = {"stdio", "streamable-http", "sse"}

passed = 0
failed = 0


def check(condition: bool, message: str) -> None:
    global passed, failed
    if condition:
        passed += 1
        print(f"[PASS] {message}")
    else:
        failed += 1
        print(f"[FAIL] {message}")


def read(rel: str) -> str:
    return (ROOT / rel).read_text(encoding="utf-8")


def load_json(rel: str) -> dict:
    return json.loads(read(rel))


def frontmatter(text: str) -> tuple[dict, str]:
    lines = text.splitlines()
    if not lines or lines[0].strip() != "---":
        return {}, text
    try:
        end = lines.index("---", 1)
    except ValueError:
        return {}, text
    fields: dict[str, str] = {}
    for line in lines[1:end]:
        m = re.match(r"^([A-Za-z][A-Za-z0-9-]*):\s*(.*)$", line)
        if m:
            fields[m.group(1)] = m.group(2).strip()
        m_nested = re.match(r"^\s+status:\s*(\S+)", line)
        if m_nested:
            fields["nested_status"] = m_nested.group(1)
    return fields, "\n".join(lines[end + 1:])


def check_plugin_manifest() -> None:
    p = load_json("plugin.json")
    check(p.get("$schema") == "https://agent-plugins.org/schemas/1.0.0/plugin.schema.json",
          "plugin.json $schema 为 Agent Plugins 1.0.0")
    check(isinstance(p.get("name"), str) and bool(NAME_RE.fullmatch(p["name"])) and len(p["name"]) <= 64,
          "plugin.json name 为合法 kebab-case 且长度有界")
    check(bool(p.get("description")), "plugin.json description 非空")
    check(set(p) <= PLUGIN_KEYS, "plugin.json 未使用 schema 禁止的顶层字段")
    check(isinstance(p.get("extensions", {}).get("com.openai"), dict),
          "extensions.com.openai 为对象，OpenAI 专属配置集中在此")
    check("skills" not in p, "portable manifest 不声明 skills 字段（由根目录固定发现）")


def check_mcp_manifest() -> None:
    m = load_json("mcp.json")
    check(m.get("$schema") == "https://agent-plugins.org/schemas/1.0.0/mcp.schema.json",
          "mcp.json $schema 为 Agent Plugins MCP 1.0.0")
    servers = m.get("mcpServers")
    check(isinstance(servers, dict) and bool(servers), "mcpServers 非空对象")
    for name, server in (servers or {}).items():
        check(server.get("type") in TRANSPORTS, f"server {name} 声明合法 transport type")
        if server.get("type") == "stdio":
            check(bool(server.get("command")), f"server {name} stdio command 非空")
            check("url" not in server, f"server {name} 未填写假 endpoint URL")
            check(not re.search(r"[A-Za-z]:[\\/]", server.get("command", "")),
                  f"server {name} command 未硬编码本机绝对路径")


def check_skill_tree() -> None:
    """Only skills/ is auto-discovered; drafts/ must hold the pending ones."""
    skills_dir = ROOT / "skills"
    drafts_dir = ROOT / "drafts" / "skills"
    packaged = {p.name for p in skills_dir.iterdir() if p.is_dir()}
    drafts = {p.name for p in drafts_dir.iterdir() if p.is_dir()} if drafts_dir.exists() else set()
    check(packaged == EXECUTABLE_SKILLS,
          "skills/ 包含四项已本地验收的只读 Skill")
    check(drafts == PENDING_SKILLS,
          "drafts/skills/ 无尚未接通的查询 Skill")
    check(not (packaged & PENDING_SKILLS),
          "pending Skill 不在可安装包的 skills/ 中发现路径内")

    for base, names in (("skills", EXECUTABLE_SKILLS), ("drafts/skills", PENDING_SKILLS)):
        for name in sorted(names):
            skill = ROOT / base / name
            sk = (skill / "SKILL.md").read_text(encoding="utf-8")
            fields, body = frontmatter(sk)
            check(fields.get("name") == name and bool(NAME_RE.fullmatch(fields.get("name", ""))),
                  f"{name}: frontmatter name 合法且等于目录名")
            desc = fields.get("description", "")
            check(0 < len(desc) <= 1024, f"{name}: description 长度 1-1024")
            check(len(sk.splitlines()) < 500, f"{name}: SKILL.md 少于 500 行")
            check(bool(list((skill / "references").glob("*.md"))),
                  f"{name}: 包含 references/ 参考文档")
            yaml_text = (skill / "agents" / "openai.yaml").read_text(encoding="utf-8")
            values = re.findall(r'^\s*value:\s*"?([^"\n]+)"?\s*$', yaml_text, re.M)
            check("transport:" not in yaml_text and "url:" not in yaml_text,
                  f"{name}: 未填假 transport/url")
            check(not re.search(r"[A-Za-z]:[\\/]", sk + yaml_text),
                  f"{name}: 未硬编码本机绝对路径")
            if name in EXECUTABLE_SKILLS:
                check(fields.get("nested_status") == "verified-local-read-only",
                      f"{name}: 标记为可执行只读子集")
                check(any(tool in body for tool in FROZEN_TOOLS),
                      f"{name}: 正文引用冻结工具")
                check(not values, f"{name}: 未猜 server identity/value，依赖留空")
            else:
                check(fields.get("nested_status") == "pending-not-registered",
                      f"{name}: 明确标记为未接入/未注册")
                check("未接入" in body, f"{name}: 正文说明未接入")
                check(not values, f"{name}: 未声明任何 dependencies.tools")


def check_workflow_contracts() -> None:
    c = load_json("workflows/contracts.json")
    check(set(c.get("allowed_tools", [])) == FROZEN_TOOLS,
          "工作流契约的 allowed_tools 恰为两个冻结工具")
    result_fields = set(c["tools"]["get_task"]["result_fields"])
    blacklist = {"external_key", "external_url", "account_id", "path", "cookie", "token", "error_raw"}
    check(not (result_fields & blacklist), "get_task result 白名单与黑名单无交集")
    check("task_id" in c["tools"]["get_task"]["input_fields"], "get_task 输入含 task_id")
    check(not c["tools"]["get_system_status"]["input_fields"], "get_system_status 不接受参数字段")
    actual = load_json("workflows/tools-list.json")
    tools = {t["name"]: t for t in actual["tools"]}
    check(set(tools) == set(c["tools"]) == FROZEN_TOOLS, "actual tools/list and contract agree")
    check(len(tools) == 42, "42 approved local read tools")
    for name, tool in tools.items():
        info = c["tools"][name]
        check(tool["annotations"].get("readOnlyHint") is True and tool["annotations"].get("destructiveHint") is False, name + ": read-only annotations")
        check(tool["inputSchema"].get("additionalProperties") is False and set(info["input_fields"]) == set(tool["inputSchema"].get("properties", {})), name + ": strict input schema")
        check(info["upstream"].startswith("GET /api/mcp/v1/") and info["scope"].startswith("read:"), name + ": dedicated GET and scope")
        check(set(info["result_fields"]) == set(tool["outputSchema"]["properties"][info["output_key"]].get("properties", {})), name + ": typed output fields")
    for wf, spec in c["workflows"].items():
        called = {call["tool"] for call in spec["calls"]}
        check(called <= FROZEN_TOOLS, f"工作流 {wf} 只调用冻结工具")
        doc = read(f"workflows/{spec['doc']}")
        for caveat in spec["required_caveats"]:
            check(caveat in doc or caveat in read("workflows/contracts.json"),
                  f"工作流 {wf} 保留必要边界说明：{caveat}")


def render_health(fixture: dict) -> str:
    lines = []
    if fixture.get("ok") and (fixture.get("status") or {}).get("health_ok"):
        lines.append("在观测时间 GotoBot API 的 /health 返回成功，探活成功")
    else:
        code = (fixture.get("error") or {}).get("code", "UNKNOWN")
        lines.append(f"本次查询未能到达受控 API 或探活未成功，错误码 {code}")
    lines.append(f"观测时间：{(fixture.get('status') or {}).get('observed_at')}")
    lines.append("只覆盖受控 API 探活，不代表整机、采集、录制、队列或投递目标健康")
    return "\n".join(lines)


def render_task(fixture: dict, whitelist: set[str]) -> str:
    if not fixture.get("ok"):
        return f"错误 {fixture['error']['code']}，稍后重查"
    safe = {k: v for k, v in (fixture.get("task") or {}).items() if k in whitelist}
    lines = [f"任务 ID：{safe.get('task_id')}", f"状态：{safe.get('status', '未知')}",
             f"观测时间：{safe.get('updated_at')}"]
    lines.append("终态：" + str(safe.get("terminal", "未提供")) +
                 "；必需交付完成：" + str(safe.get("required_deliveries_complete", "未提供")))
    lines.append(f"失败 {safe.get('failed_deliveries')} / 未知 {safe.get('uncertain_deliveries')}"
                 f" / 待回执 {safe.get('pending_deliveries')}")
    if safe.get("uncertain_deliveries", 0) > 0:
        lines.append("存在结果未知的目标，需对账，不得重发")
    if safe.get("pending_deliveries", 0) > 0:
        lines.append("仍有目标待回执，不等于交付成功")
    lines.append("未提供进度百分比")
    return "\n".join(lines)


def check_fixtures() -> None:
    c = load_json("workflows/contracts.json")
    fixtures = c["fixtures"]
    ok = render_health(fixtures["health_ok"])
    check("探活成功" in ok and "不代表整机" in ok,
          "健康成功 fixture：表达探活成功、整机边界与观测时间")
    bad = render_health(fixtures["health_unreachable"])
    check("未能到达" in bad and "探活成功" not in bad and "UPSTREAM_UNAVAILABLE" in bad,
          "健康失败 fixture：按错误码表达，不误报成功")

    white = set(c["tools"]["get_task"]["result_fields"])
    partial = fixtures["task_partial_uncertain"]
    out = render_task(partial, white)
    check("需对账" in out and "已全部交付" not in out and "%" not in out,
          "任务 fixture：uncertain 表达为需对账，且不编造百分比")
    check("终态" in out and "必需交付完成" in out,
          "任务 fixture：保留终态、必需交付与观测时间")
    pending = render_task(fixtures["task_pending"], white)
    check("待回执" in pending and "不等于交付成功" in pending,
          "任务 fixture：pending 不等于成功")


def check_ui_design() -> None:
    design = read("ui/DESIGN.md")
    for token in ("_meta.ui.resourceUri", "text/html;profile=mcp-app", "RESOURCE_MIME_TYPE",
                  "callServerTool", "connectDomains", "resourceDomains", "frameDomains",
                  "不显示、不估算"):
        check(token in design, f"UI 设计包含必要元素：{token}")
    check("get_delivery_receipts" in design and "未实现" in design,
          "UI 设计规划后续回执视图，但标注未实现、不造假交互")
    html = read("ui/task-card.example.html")
    check(not re.search(r"\.innerHTML\s*=", html), "UI 骨架未使用 innerHTML 拼接工具数据")


def check_no_fake_credentials() -> None:
    suspicious = []
    for path in ROOT.rglob("*"):
        if path.is_file() and path.suffix in {".json", ".md", ".yaml", ".py", ".html"}:
            text = path.read_text(encoding="utf-8", errors="replace")
            if re.search(r"Bearer\s+[A-Za-z0-9._-]{20,}", text) or re.search(r"sk-[A-Za-z0-9]{20,}", text):
                suspicious.append(str(path.relative_to(ROOT)))
    check(not suspicious, "仓库内未发现疑似凭据字符串" + (f"：{suspicious}" if suspicious else ""))


def main() -> int:
    print(f"GotoRelay plugin self-consistency check (NOT official validator; root={ROOT})")
    check_plugin_manifest()
    check_mcp_manifest()
    check_skill_tree()
    check_workflow_contracts()
    check_fixtures()
    check_ui_design()
    check_no_fake_credentials()
    print(f"\nSummary: {passed} passed, {failed} failed (self-consistency only)")
    return 1 if failed else 0


if __name__ == "__main__":
    sys.exit(main())
