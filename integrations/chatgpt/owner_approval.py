#!/usr/bin/env python3
"""Trusted local interactive owner approval. Never run as an MCP/model tool."""
import argparse
import getpass
import ipaddress
import json
import re
import sys
import urllib.error
import urllib.parse
import urllib.request


class NoRedirect(urllib.request.HTTPRedirectHandler):
    def redirect_request(self, *args, **kwargs):
        return None


def validate_origin(raw):
    u = urllib.parse.urlsplit(raw)
    if (u.scheme != "http" or u.username is not None or u.password is not None
            or u.path not in ("", "/") or u.query or u.fragment
            or not u.hostname or not u.port or not ipaddress.ip_address(u.hostname).is_loopback):
        raise ValueError("literal loopback HTTP origin with port required")
    return raw.rstrip("/")


def request(opener, origin, path, token, body=None):
    data = None if body is None else json.dumps(body).encode("utf-8")
    req = urllib.request.Request(origin + "/api/mcp/v1/owner/" + path, data=data,
                                 headers={"X-MCP-Owner-Approval-Token": token,
                                          "Content-Type": "application/json"})
    with opener.open(req, timeout=15) as response:
        raw = response.read(2 * 1024 * 1024 + 1)
    if len(raw) > 2 * 1024 * 1024:
        raise ValueError("response too large")
    return json.loads(raw)["data"]


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("operation_id")
    parser.add_argument("--origin", default="http://127.0.0.1:8767")
    args = parser.parse_args()
    if not sys.stdin.isatty() or not sys.stdout.isatty():
        raise ValueError("interactive owner terminal required")
    origin = validate_origin(args.origin)
    if not re.fullmatch(r"op_[A-Za-z0-9_-]{1,150}", args.operation_id):
        raise ValueError("invalid operation ID")
    token = getpass.getpass("Independent owner approval token (not adapter token): ")
    if not token:
        raise ValueError("owner credential required")
    opener = urllib.request.build_opener(urllib.request.ProxyHandler({}), NoRedirect())
    op = request(opener, origin, "operation?id=" + urllib.parse.quote(args.operation_id, safe=""), token)
    if op.get("operation_id") != args.operation_id:
        raise ValueError("operation identity mismatch")
    digest = op["plan_digest"]
    if not re.fullmatch(r"[a-f0-9]{64}", digest):
        raise ValueError("invalid plan digest")
    print(json.dumps(op, indent=2, ensure_ascii=False))
    if op["state"] not in ("awaiting_approval", "approved", "prepared"):
        return
    answer = input("Type APPROVE or REJECT followed by the exact displayed plan digest, or press Enter to exit: ").strip()
    action = None
    if answer == "APPROVE " + digest and op["state"] == "awaiting_approval":
        action = "approve"
    elif answer == "REJECT " + digest:
        action = "reject"
    if action is None:
        print("No approval or rejection sent.")
        return
    result = request(opener, origin, action, token,
                     {"operation_id": args.operation_id, "plan_digest": digest})
    print(json.dumps(result, indent=2, ensure_ascii=False))
    print("No execution was requested by this owner client.")


if __name__ == "__main__":
    try:
        main()
    except (ValueError, KeyError, OSError, urllib.error.URLError):
        print("Owner request rejected or unavailable; inspect the same operation. No blind retry.", file=sys.stderr)
        sys.exit(1)
