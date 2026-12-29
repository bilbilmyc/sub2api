"""Private control protocol for the veFaaS event handler. Nothing logs signed URLs."""

import base64
import hashlib
import http.client
import json
import os
import re
import ssl
import struct
import threading
import time
from pathlib import Path
from urllib.parse import parse_qsl, urlsplit

from Cryptodome.Cipher import AES

PROTOCOL = b"sub2-video-v1"
LIMIT = 256 << 20
CHUNK = 256 << 10
ROOT = Path(__file__).resolve().parent
_seen = {}
_lock = threading.Lock()


class Rejected(Exception):
    pass


def require(ok, reason="invalid_source"):
    if not ok:
        raise Rejected(reason)


def unpack(event, key):
    if (
        not isinstance(event, dict)
        or event.get("httpMethod", event.get("method", "POST")) != "POST"
    ):
        raise ValueError()
    if "box" not in event:
        data = event.get("body", event.get("data"))
        if event.get("isBase64Encoded"):
            data = base64.b64decode(data, validate=True)
        event = data if isinstance(data, dict) else json.loads(data)
    encoded = event["box"]
    if not isinstance(encoded, str) or len(encoded) > 49152:
        raise ValueError()
    buf = base64.b64decode(encoded, validate=True)
    nonce = buf[:12]
    cipher = AES.new(key, AES.MODE_GCM, nonce=nonce)
    cipher.update(PROTOCOL)
    job = json.loads(cipher.decrypt_and_verify(buf[12:-16], buf[-16:]))
    now = int(time.time())
    if not isinstance(job, dict) or not now < job["expires"] <= now + 90:
        raise ValueError()
    # Limit duplicate events within one warm instance. Conditional PUT also
    # protects an already-created destination across instances.
    with _lock:
        for old in [n for n, deadline in _seen.items() if deadline <= now]:
            del _seen[old]
        if nonce in _seen or len(_seen) >= 1024:
            raise ValueError()
        _seen[nonce] = job["expires"]
    return nonce, job


def endpoint(raw, hosts=None):
    require(isinstance(raw, str) and 0 < len(raw) <= 8192 and raw.isascii())
    require(all(32 < ord(ch) < 127 and ch != chr(92) for ch in raw))
    u = urlsplit(raw)
    require(
        u.scheme == "https"
        and u.netloc == u.hostname
        and u.hostname
        and u.path.startswith("/")
        and len(u.path) > 1
        and not u.fragment
        and u.query
    )
    if hosts is None:
        require(
            u.hostname.endswith((".oaiusercontent.com", ".blob.core.windows.net")),
            "upload_failed",
        )
    else:
        require(u.hostname in hosts)
        query = parse_qsl(u.query, keep_blank_values=True, max_num_fields=64)
        require(sum(k.lower() == "x-tos-signature" and bool(v) for k, v in query) == 1)
        require(
            not any(
                k.lower()
                in {
                    "x-tos-process",
                    "x-tos-save-object",
                    "x-tos-save-bucket",
                    "x-tos-callback",
                }
                for k, v in query
            )
        )
    return u.hostname, u.path + "?" + u.query


def check_track(buf):
    # Bounded MP4 metadata walk. No external decoder and no parsing of samples.
    count = 0

    def walk(left, right, path):
        nonlocal count
        while left < right:
            count += 1
            require(count <= 16384 and right - left >= 8)
            n, kind = struct.unpack_from(">I4s", buf, left)
            start = left + 8
            if n == 1:
                require(right - start >= 8)
                n = struct.unpack_from(">Q", buf, start)[0]
                start += 8
            if n == 0:
                n = right - left
            end = left + n
            require(start <= end <= right)
            if kind == path[0]:
                if len(path) > 1:
                    if walk(start, end, path[1:]):
                        return True
                elif start + 12 <= end and buf[start + 8 : start + 12] == b"vide":
                    return True
            left = end
        return False

    return walk(0, len(buf), (b"trak", b"mdia", b"hdlr"))


def inspect_mp4(host, path):
    # GET signatures need not authorize HEAD. Read at most 12 bounded ranges.
    length = 0
    etag = ""
    window = b""
    offset = 0
    reads = 0
    budget = 8 << 20

    def read(at, n):
        nonlocal length, etag, window, offset, reads, budget
        if not offset <= at <= at + n <= offset + len(window):
            reads += 1
            require(reads <= 12 and n <= budget)
            size = min(budget, max(n, 65536))
            headers = {
                "Range": f"bytes={at}-{at + size - 1}",
                "Accept-Encoding": "identity",
            }
            if etag:
                headers["If-Match"] = etag
            conn = http.client.HTTPSConnection(host, timeout=8)
            try:
                conn.request("GET", path, headers=headers)
                obj = conn.getresponse()
                require(obj.status < 500, "source_unavailable")
                require(obj.status == 206)
                match = re.fullmatch(
                    r"bytes (\d+)-(\d+)/(\d+)", obj.getheader("Content-Range", "")
                )
                require(match and int(match[1]) == at)
                total = int(match[3])
                require(0 < total <= LIMIT, "too_large")
                tag = obj.getheader("ETag", "")
                require(0 < len(tag) <= 192 and not tag.startswith("W/"))
                require(not etag or (etag == tag and total == length))
                etag, length = tag, total
                offset = at
                window = obj.read(size)
                budget -= len(window)
            finally:
                conn.close()
        require(n <= len(window) - (at - offset))
        return window[at - offset : at - offset + n]

    at = 0
    track = media = False
    for _ in range(4096):
        n, kind = struct.unpack(">I4s", read(at, 8))
        header = 8
        if n == 1:
            n = struct.unpack(">Q", read(at + 8, 8))[0]
            header = 16
        elif n == 0:
            n = length - at
        require(header <= n <= length - at)
        if at == 0:
            require(kind == b"ftyp" and 8 <= n - header <= 4096)
            brands = read(header, n - header)
            require(
                any(
                    brands[i : i + 4]
                    in (
                        b"isom",
                        b"iso2",
                        b"iso4",
                        b"iso5",
                        b"iso6",
                        b"mp41",
                        b"mp42",
                        b"avc1",
                        b"M4V ",
                        b"dash",
                    )
                    for i in range(0, len(brands), 4)
                    if i != 4
                )
            )
        if kind == b"moov":
            require(not track)
            track = check_track(read(at + header, n - header))
            require(track)
        if kind == b"mdat" and n > header:
            media = True
        at += n
        if at == length:
            break
    require(at == length and track and media)
    return {"status": "ok", "size": length, "etag": etag}


def check_status(status, expected, reason):
    if status in (408, 429, 500, 502, 503, 504):
        raise ConnectionError()
    require(status == expected, reason)


def wait_continue(sock):
    sock.settimeout(2)
    data = bytearray()
    try:
        while b"\r\n\r\n" not in data:
            chunk = sock.recv(1024)
            if not chunk:
                raise EOFError()
            data.extend(chunk)
            require(len(data) < 8192, "upload_failed")
        status = int(data.split(b" ", 2)[1])
        check_status(status, 100, "upload_failed")
    except TimeoutError:
        if data:
            raise
    finally:
        sock.settimeout(30)


def put_once(job, hosts, deadline):
    src_host, src_path = endpoint(job["source"], hosts)
    dst_host, dst_path = endpoint(job["destination"])
    size = job["size"]
    require(0 < size <= LIMIT, "too_large")
    headers = job.get("headers", {}).copy()
    for k, v in headers.items():
        require(
            (
                k
                in (
                    "content-type",
                    "x-ms-blob-type",
                    "x-ms-version",
                    "x-ms-blob-content-type",
                    "x-ms-encryption-scope",
                )
                or k.startswith("x-ms-meta-")
            )
            and isinstance(v, str)
            and "\n" not in v
            and "\r" not in v,
            "upload_failed",
        )
    headers.update(
        {
            "content-length": str(size),
            "x-ms-blob-type": "BlockBlob",
            "expect": "100-continue",
            "if-none-match": "*",
        }
    )
    headers.setdefault("content-type", "video/mp4")
    src = http.client.HTTPSConnection(src_host, timeout=20)
    dst = http.client.HTTPSConnection(dst_host, timeout=30)
    try:
        src.request(
            "GET",
            src_path,
            headers={"If-Match": job["etag"], "Accept-Encoding": "identity"},
        )
        obj = src.getresponse()
        check_status(obj.status, 200, "invalid_source")
        require(
            obj.getheader("ETag") == job["etag"]
            and obj.getheader("Content-Length") == str(size)
            and not obj.getheader("Transfer-Encoding")
            and obj.getheader("Content-Encoding", "identity") == "identity"
        )
        dst.request("PUT", dst_path, headers=headers)
        wait_continue(dst.sock)
        digest = hashlib.sha256()
        sent = 0
        while sent < size:
            require(time.monotonic() < deadline, "deadline")
            part = obj.read(min(size - sent, CHUNK))
            if not part:
                raise EOFError()
            dst.send(part)
            digest.update(part)
            sent += len(part)
        reply = dst.getresponse()
        check_status(reply.status, 201, "upload_failed")
        return {
            "status": "ok",
            "size": sent,
            "sha256": digest.hexdigest(),
            "etag": job["etag"],
        }
    finally:
        src.close()
        dst.close()


def execute(job, hosts, probe_host):
    deadline = time.monotonic() + 172
    attempts = 0
    while attempts < 3:
        attempts += 1
        try:
            if job["op"] == "health":
                # TLS + HTTP reachability only. The real upload is the write check.
                require(
                    re.fullmatch(
                        r"[a-zA-Z0-9-]+\.(?:oaiusercontent\.com|blob\.core\.windows\.net)",
                        probe_host,
                    ),
                    "network_error",
                )
                conn = http.client.HTTPSConnection(probe_host, timeout=5)
                try:
                    conn.request("HEAD", "/")
                    reply = conn.getresponse()
                    if reply.status >= 500 or reply.status in (408, 429):
                        raise ConnectionError()
                    result = {"status": "ok", "http_status": reply.status}
                finally:
                    conn.close()
            elif job["op"] == "inspect":
                result = inspect_mp4(*endpoint(job["source"], hosts))
            elif job["op"] == "upload":
                result = put_once(job, hosts, deadline)
            else:
                raise Rejected("invalid_source")
            return {**result, "attempts": attempts}
        except Rejected as exc:
            return {"status": str(exc), "attempts": attempts}
        except ssl.SSLCertVerificationError:
            break
        except (OSError, EOFError, http.client.HTTPException):
            if attempts == 3 or deadline - time.monotonic() < 35:
                break
            time.sleep(0.4 * attempts)
    return {"status": "network_error", "attempts": attempts}


def handler(event, context):
    # Never include exceptions, events, signed links or response bodies in logs.
    try:
        cfg = json.loads((ROOT / "runtime.json").read_bytes())
        key = base64.b64decode(cfg["key"], validate=True)
        nonce, job = unpack(event, key)
        result = execute(job, set(cfg["hosts"]), cfg["probe_host"])
        cipher = AES.new(key, AES.MODE_GCM, nonce=os.urandom(12))
        cipher.update(PROTOCOL + b"/reply/" + nonce)
        ciphertext, tag = cipher.encrypt_and_digest(json.dumps(result).encode())
        box = base64.b64encode(cipher.nonce + ciphertext + tag).decode()
        return {
            "statusCode": 200,
            "headers": {
                "Content-Type": "application/json",
                "Cache-Control": "no-store",
            },
            "body": json.dumps({"box": box}),
        }
    except (
        KeyError,
        AttributeError,
        TypeError,
        IndexError,
        ValueError,
        OverflowError,
        struct.error,
        OSError,
    ):
        return {"statusCode": 403, "body": "rejected"}
