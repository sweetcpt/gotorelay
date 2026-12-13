"""Resolve the GotoBot configuration used for local API authentication.

The unified data layout is opt-in: without GOTORELAY_DATA_DIR the historical
/opt/tg-bot-go/config.yaml path is kept for existing deployments.
"""
from __future__ import annotations

import os
from pathlib import Path


def tgbot_config_path() -> Path:
    explicit = os.environ.get("GOTORELAY_GOTOBOT_CONFIG", "").strip()
    if explicit:
        return Path(explicit).expanduser()
    data_root = os.environ.get("GOTORELAY_DATA_DIR", "").strip()
    if data_root:
        return Path(data_root).expanduser() / "config" / "config.yaml"
    return Path("/opt/tg-bot-go/config.yaml")