"""Build a private deployment package outside the repository."""

import base64
import json
import os
import re
import sys
import zipfile
from pathlib import Path

os.umask(0o077)
root = Path(__file__).resolve().parent
out = Path.cwd()
if out.is_relative_to(root.parents[1]) or out.stat().st_mode & 0o077:
    sys.exit("Use a private working directory outside the checkout")
config = Path(sys.argv[1])
if config.stat().st_mode & 0o007:
    sys.exit("Private config must not be world-accessible")
cfg = json.loads(config.read_text())
secret = base64.b64decode(cfg["key"], validate=True)
if len(secret) != 32 or not cfg["hosts"]:
    sys.exit("Invalid relay config")
vendor = out / "package" / "Cryptodome"
if not (vendor / "Cipher" / "AES.py").is_file():
    sys.exit("Install Linux pycryptodomex in ./package")
runtime = {"key": cfg["key"], "hosts": cfg["hosts"], "probe_host": sys.argv[2]}
groups = cfg.get("public_group_ids", [])
if not isinstance(groups, list) or any(type(g) is not int or g <= 0 for g in groups):
    sys.exit("Invalid public video groups")
runtime["public_group_ids"] = groups
if cfg.get("iam_key") or cfg.get("iam_rules"):
    iam = base64.b64decode(cfg["iam_key"], validate=True)
    if (
        len(iam) != 32
        or iam == secret
        or not (out / "package/tos/clientv2.py").is_file()
    ):
        sys.exit("Provide a distinct IAM control key and install the TOS SDK")
    for rule in cfg.get("iam_rules", []):
        if (
            not isinstance(rule, dict)
            or set(rule)
            - {
                "group_id",
                "bucket",
                "owner_id",
                "object",
                "prefix",
                "verify_only",
                "until",
            }
            or type(rule.get("group_id")) is not int
            or rule["group_id"] <= 0
            or ("bucket" in rule) == ("owner_id" in rule)
            or (
                "bucket" in rule
                and rule["bucket"] not in {h.split(".")[0] for h in cfg["hosts"]}
            )
            or (
                "owner_id" in rule
                and (
                    not isinstance(rule["owner_id"], str)
                    or not re.fullmatch(r"[0-9]{1,32}", rule["owner_id"])
                )
            )
            or (
                "prefix" in rule
                and (not rule["prefix"].endswith("/") or "object" in rule)
            )
            or ("object" in rule and not rule["object"])
            or ("verify_only" in rule and type(rule["verify_only"]) is not bool)
            or (
                "until" in rule
                and (type(rule["until"]) is not int or rule["until"] <= 0)
            )
        ):
            sys.exit("Invalid role scope")
    runtime.update(iam_key=cfg["iam_key"], iam_rules=cfg.get("iam_rules", []))
with zipfile.ZipFile("relay.zip", "w") as z:

    def add(name, data):
        item = zipfile.ZipInfo(name)
        item.create_system = 3
        item.external_attr = 0o100644 << 16
        z.writestr(item, data, compress_type=zipfile.ZIP_DEFLATED)

    add("index.py", (root / "index.py").read_bytes())
    add("public_https.py", (root / "public_https.py").read_bytes())
    add("runtime.json", json.dumps(runtime))
    for path in sorted((out / "package").rglob("*")):
        if (
            not path.is_file()
            or path.is_symlink()
            or "__pycache__" in path.parts
            or "SelfTest" in path.parts
        ):
            continue
        rel = path.relative_to(out / "package")
        if (
            rel.parts[0]
            in (
                "Cryptodome",
                "tos",
                "requests",
                "urllib3",
                "pytz",
                "six.py",
                "crcmod",
                "certifi",
                "charset_normalizer",
                "idna",
                "deprecated",
                "wrapt",
                "wrapt.libs",
            )
            or rel.parts[0].endswith(".dist-info")
        ) and path.suffix not in (".pyc", ".pyi"):
            if path.suffix == ".so" and path.read_bytes()[:4] != b"\x7fELF":
                sys.exit("Non-Linux library in package")
            add(str(rel), path.read_bytes())
