import importlib.util
import pathlib
import tempfile
import unittest

from upstream.showroom_recorder.utils.transfer_priority import load_showroom_priority


class TransferPriorityTests(unittest.TestCase):
    def test_room_preference_and_destination_order_are_independent(self):
        with tempfile.TemporaryDirectory() as root:
            path = pathlib.Path(root) / "priorities.json"
            path.write_text(
                '{"download":[{"site":"showroom","priority":1},'
                '{"site":"showroom","account":"room-a","priority":5}],'
                '"upload":["bilibili","telegram","openlist"]}',
                encoding="utf-8",
            )
            priorities = load_showroom_priority({"transfer_priority_file": str(path)})
            self.assertEqual(priorities.source("ROOM-A"), 5)
            self.assertEqual(priorities.source("room-b"), 1)
            self.assertLess(priorities.target("bilibili"), priorities.target("telegram"))
            self.assertLess(priorities.target("telegram"), priorities.target("openlist"))

    @unittest.skipUnless(importlib.util.find_spec("yaml"), "requires PyYAML for the canonical People file")
    def test_person_priority_uses_the_existing_showroom_binding(self):
        with tempfile.TemporaryDirectory() as root:
            path = pathlib.Path(root) / "priorities.json"
            path.write_text('{"download":[{"person_id":"person-a","priority":8}]}', encoding="utf-8")
            people = pathlib.Path(root) / "people.yaml"
            people.write_text(
                "people:\n"
                "  - id: person-a\n"
                "    enabled: true\n"
                "    bindings:\n"
                "      - platform: showroom\n"
                "        account_id: room-a\n"
                "        enabled: true\n",
                encoding="utf-8",
            )
            priorities = load_showroom_priority({
                "transfer_priority_file": str(path),
                "priority_people_file": str(people),
            })
            self.assertEqual(priorities.source("ROOM-A"), 8)
            self.assertEqual(priorities.source("room-b"), 0)
