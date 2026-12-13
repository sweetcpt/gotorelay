#!/usr/bin/env python3
"""Validate deterministic fixture packaging; not a real host import."""
import hashlib
import json
import tempfile
import unittest
from pathlib import Path
from zipfile import ZipFile

from jsonschema import Draft202012Validator
from package_remote import ROOT, SKILLS, make_package


class PackageTest(unittest.TestCase):
    def test_fixture(self):
        url = "https://mcp.example.com/mcp"
        with tempfile.TemporaryDirectory() as tmp:
            a, b = Path(tmp) / "a.zip", Path(tmp) / "b.zip"
            with self.assertRaises(ValueError):
                make_package(url, a)
            with self.assertRaises(ValueError):
                make_package("http://mcp.example.com/mcp", a, True)
            self.assertEqual(make_package(url, a, True), make_package(url, b, True))
            self.assertEqual(a.read_bytes(), b.read_bytes())
            with ZipFile(a) as z:
                self.assertIsNone(z.testzip())
                self.assertEqual(len(z.namelist()), len(set(z.namelist())))
                plugin, mcp = (json.loads(z.read(n)) for n in ("plugin.json", "mcp.json"))
                self.assertEqual(plugin["version"], "1.1.0")
                self.assertEqual(set(mcp["mcpServers"]), {"gotorelay"})
                server = mcp["mcpServers"]["gotorelay"]
                self.assertEqual(server.pop("extensions"), {"com.openai": {"auth": {
                    "type": "oauth", "client": {"mode": "dcr"},
                    "resource": url, "baseScopes": ["mcp:read"],
                }}})
                self.assertEqual(server, {"type": "streamable-http", "url": url})
                for name, instance, expected in [
                    ("plugin", plugin, "0a4aad95ce337878ad38802ebf0daa3fde76abe3f65400c86bcbb1ec0b3ab883"),
                    ("mcp", mcp, "6539175bfcdf43085855183e86da40ea94b166547a72b47ae9a0a390516d3acb"),
                ]:
                    raw = (ROOT / "tests" / "schemas" / (name + ".schema.json")).read_bytes()
                    self.assertEqual(hashlib.sha256(raw).hexdigest(), expected)
                    Draft202012Validator(json.loads(raw)).validate(instance)
                for skill in SKILLS:
                    self.assertIn(f"skills/{skill}/SKILL.md", z.namelist())
                for name in z.namelist():
                    self.assertTrue(name in {"plugin.json", "mcp.json"} or
                                    name.startswith(("skills/", "workflows/")), name)


if __name__ == "__main__":
    unittest.main(verbosity=2)
