#!/usr/bin/env python
# -*- coding: utf-8 -*-

import os

def get_app_root_dir():
    """
    获取应用根目录，兼容开发环境和打包环境

    Returns:
        str: 应用根目录路径
    """
    # tgbot integration: Y2A's publisher writes task logs beneath the app
    # root. Keep runtime files out of the source tree and the Git index.
    app_root = os.environ.get("TGBOT_Y2A_RUNTIME_ROOT") or os.path.join(
        os.path.expanduser("~"), ".local", "state", "tgbot-y2a"
    )
    os.makedirs(app_root, mode=0o700, exist_ok=True)

    return app_root

def get_app_subdir(subdir_name):
    """
    获取应用子目录路径

    Args:
        subdir_name (str): 子目录名称，如 'config', 'logs', 'db' 等

    Returns:
        str: 子目录的完整路径
    """
    return os.path.join(get_app_root_dir(), subdir_name)
