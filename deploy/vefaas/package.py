"""Build a private deployment package outside the repository."""

import base64
import json
import os
import sys
import zipfile
from pathlib import Path

os.umask(0o077)
root = Path(__file__).resolve().parent
out = Path.cwd()
if out.is_relative_to(root.parents[1]) or out.stat().st_mode & 0o077:
    sys.exit("Use a private working directory outside the checkout")
cfg = json.loads(Path(sys.argv[1]).read_text())
secret = base64.b64decode(cfg["key"], validate=True)
if len(secret) != 32 or not cfg["hosts"]:
    sys.exit("Invalid relay config")
vendor = out / "package" / "Cryptodome"
if not (vendor / "Cipher" / "AES.py").is_file():
    sys.exit("Install Linux pycryptodomex in ./package")
with zipfile.ZipFile("relay.zip", "w") as z:

    def add(name, data):
        item = zipfile.ZipInfo(name)
        item.create_system = 3
        item.external_attr = 0o100644 << 16
        z.writestr(item, data, compress_type=zipfile.ZIP_DEFLATED)

    add("index.py", (root / "index.py").read_bytes())
    add(
        "runtime.json",
        json.dumps(
            {"key": cfg["key"], "hosts": cfg["hosts"], "probe_host": sys.argv[2]}
        ),
    )
    for path in sorted((out / "package").rglob("*")):
        if (
            not path.is_file()
            or path.is_symlink()
            or "__pycache__" in path.parts
            or "SelfTest" in path.parts
        ):
            continue
        rel = path.relative_to(out / "package")
        if rel.parts[0] in (
            "Cryptodome",
            "pycryptodomex-3.23.0.dist-info",
        ) and path.suffix not in (".pyc", ".pyi"):
            add(str(rel), path.read_bytes())
