"""Read the shared download and delivery priority policy for SHOWROOM."""

import json
import logging
import os


class TransferPriority:
    def __init__(self, download=(), upload=(), people=None):
        self.download = download
        self.upload = {target: index for index, target in enumerate(upload)}
        self.people = people or {}

    def source(self, room):
        room = room.strip().lower()
        person = self.people.get(room, "")
        best = (-1, 0)
        for rule in self.download:
            site = rule.get("site", "").strip().lower()
            account = rule.get("account", "").strip().lower()
            person_id = rule.get("person_id", "").strip()
            if (site and site != "showroom") or (account and account != room) or (person_id and person_id != person):
                continue
            specificity = sum(bool(value) for value in (site, account, person_id))
            best = max(best, (specificity, rule.get("priority", 0)))
        return best[1]

    def target(self, target):
        return self.upload.get(target, len(self.upload))


def _showroom_people(path):
    if not path:
        return {}
    try:
        import yaml

        with open(path, encoding="utf-8") as handle:
            people = (yaml.safe_load(handle) or {}).get("people", [])
    except (ImportError, OSError, ValueError, TypeError, AttributeError) as exc:
        logging.warning("SHOWROOM 人物优先级暂不可用 (%s)", type(exc).__name__)
        return {}
    except yaml.YAMLError:
        logging.warning("SHOWROOM 人物优先级配置无法读取")
        return {}

    owners = {}
    for person in people or []:
        if not isinstance(person, dict) or not person.get("enabled", True) or not person.get("id"):
            continue
        for binding in person.get("bindings") or []:
            if not isinstance(binding, dict) or not binding.get("enabled", True) or binding.get("platform") != "showroom":
                continue
            room = str(binding.get("account_id") or "").strip().lower()
            if not room:
                continue
            person_id = str(person["id"]).strip()
            owners[room] = person_id if owners.get(room, person_id) == person_id else ""
    return owners


def load_showroom_priority(config=None):
    try:
        if config is None:
            with open("config.json", encoding="utf-8") as handle:
                config = json.load(handle)
        policy_path = config.get("transfer_priority_file")
        if not policy_path:
            return TransferPriority()
        with open(os.fspath(policy_path), encoding="utf-8-sig") as handle:
            policy = json.load(handle)
        download = policy.get("download") or []
        upload = policy.get("upload") or []
        if not isinstance(download, list) or not isinstance(upload, list):
            raise ValueError("invalid priority lists")
        for rule in download:
            if (not isinstance(rule, dict) or set(rule) - {"site", "account", "person_id", "priority"}
                    or type(rule.get("priority", 0)) is not int
                    or not 0 <= rule.get("priority", 0) <= 9
                    or any(not isinstance(rule.get(key, ""), str) for key in ("site", "account", "person_id"))):
                raise ValueError("invalid source priority")
        allowed = {"bilibili", "acfun", "telegram", "openlist", "google_drive"}
        if any(not isinstance(target, str) or target not in allowed for target in upload) or len(set(upload)) != len(upload):
            raise ValueError("invalid upload priority")
    except FileNotFoundError:
        if config is not None:
            logging.warning("SHOWROOM 优先级文件不存在，使用原有顺序")
        return TransferPriority()
    except (OSError, ValueError, TypeError, AttributeError) as exc:
        logging.warning("SHOWROOM 优先级配置不可用，使用原有顺序 (%s)", type(exc).__name__)
        return TransferPriority()

    people = _showroom_people(config.get("priority_people_file")) if any(rule.get("person_id") for rule in download) else {}
    return TransferPriority(download, upload, people)
