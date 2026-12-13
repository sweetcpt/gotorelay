#!/usr/bin/env python3
"""用标准 JSON Schema validator 校验 plugin.json / mcp.json。

这是真正的 Draft 2020-12 校验（jsonschema 库），不是自制等价检查。
需要调用方提供已下载的官方 schema 目录与含 jsonschema 的 Python：

    MCP005_SCHEMA_DIR=<dir with plugin.schema.json + mcp.schema.json> \
      <python-with-jsonschema> integrations/chatgpt/tests/validate_official.py

schema 来源与 SHA-256 记录在 EVIDENCE.md / HANDOFF.md。本脚本不联网、不改文件。
退出 0=全部通过，1=校验失败，2=环境缺失（明确报告，不冒充通过）。
"""

from __future__ import annotations

import json
import os
import sys
from pathlib import Path

ROOT = Path(__file__).resolve().parents[1]


def main() -> int:
    schema_dir = os.environ.get("MCP005_SCHEMA_DIR", "").strip()
    if not schema_dir:
        print("ENV ERROR: set MCP005_SCHEMA_DIR to the downloaded official schema directory")
        return 2
    try:
        from jsonschema import Draft202012Validator  # type: ignore
    except ImportError:
        print("ENV ERROR: jsonschema not installed in this Python; use the validation venv")
        return 2

    base = Path(schema_dir)
    pairs = [
        ("plugin.schema.json", "plugin.json"),
        ("mcp.schema.json", "mcp.json"),
    ]
    total_errors = 0
    for schema_name, target_name in pairs:
        schema_path = base / schema_name
        if not schema_path.is_file():
            print(f"ENV ERROR: missing schema {schema_path}")
            return 2
        schema = json.loads(schema_path.read_text(encoding="utf-8"))
        instance = json.loads((ROOT / target_name).read_text(encoding="utf-8"))
        validator = Draft202012Validator(schema)
        errors = sorted(validator.iter_errors(instance), key=lambda e: list(e.path))
        print(f"{target_name}: {len(errors)} schema error(s) vs {schema_name}")
        for err in errors:
            print(f"  path={list(err.path)} {err.message}")
            total_errors += 1
    print(f"\nOfficial-schema validation: {'PASS' if total_errors == 0 else 'FAIL'} ({total_errors} errors)")
    return 1 if total_errors else 0


if __name__ == "__main__":
    sys.exit(main())
