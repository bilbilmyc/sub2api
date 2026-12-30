"""Private control protocol for the veFaaS event handler. Nothing logs signed URLs."""

import base64
import errno
import hashlib
import http.client
import json
import os
import re
import ssl
import struct
import tempfile
import threading
import time
from contextlib import contextmanager
from pathlib import Path
from urllib.parse import parse_qsl, unquote, urlsplit

from Cryptodome.Cipher import AES

from public_https import Rejected, open_url, require

PROTOCOL = b"sub2-video-v1"
SCRATCH_RESERVE = 32 << 20  # Leave space for the function runtime.
CHUNK = 256 << 10
ROOT = Path(__file__).resolve().parent
_seen = {}
_lock = threading.Lock()


def envelope(event):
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
    if not isinstance(event, dict) or type(event.get("iam", False)) is not bool:
        raise ValueError()
    return event


def unpack(event, key):
    event = envelope(event)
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
    if event.get("iam", False) != ("iam_group_id" in job):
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


def owned_host(sts, owner_id, bucket, region):
    """Use the role's bucket inventory, never an endpoint supplied by a caller."""
    import tos

    local = "cn-beijing"
    client = tos.TosClientV2(
        sts[0],
        sts[1],
        f"https://tos-{local}.ivolces.com",
        local,
        security_token=sts[2],
        dns_cache_time=0,
        connection_time=4,
        socket_timeout=6,
        max_retry_count=1,
        follow_redirect_times=0,
    )
    try:
        listing = client.list_buckets()
    finally:
        client.close()
    require(str(listing.owner.id) == owner_id)
    for item in listing.buckets:
        if item.name == bucket and item.location == region:
            # Pin both the API's endpoint and the syntactically valid hostname.
            if (
                region == local
                and item.intranet_endpoint == f"tos-{region}.ivolces.com"
            ):
                return f"{bucket}.{item.intranet_endpoint}"
            require(item.extranet_endpoint == f"tos-{region}.volces.com")
            return f"{bucket}.{item.extranet_endpoint}"
    raise Rejected("invalid_source")


def iam_source(job, hosts, rules, context):
    """Resolve a strictly unsigned MP4 with request-scoped veFaaS credentials."""
    gid = job["iam_group_id"]
    require(
        type(gid) is int and gid > 0 and job["op"] in ("inspect", "verify", "upload")
    )
    raw = job["source"]
    require(isinstance(raw, str) and 0 < len(raw) <= 8192 and raw.isascii())
    require(not re.search(r"[\x00-\x20\x7f?#\\]|%2[fF]|%(?![0-9a-fA-F]{2})", raw))
    u = urlsplit(raw)
    require(u.scheme == "https" and u.netloc == u.hostname)
    match = re.fullmatch(
        r"([a-z0-9][a-z0-9-]{1,61}[a-z0-9])\.tos-([a-z0-9-]+)\.i?volces\.com", u.netloc
    )
    require(match and u.path.startswith("/"))
    bucket, region = match.groups()
    key = unquote(u.path[1:], errors="strict")
    require(0 < len(key.encode()) <= 1024 and key.endswith((".mp4", ".MP4")))
    require(not re.search(r"[\x00-\x1f\x7f%?#\\]", key))
    require(all(p not in ("", ".", "..") for p in key.split("/")))
    # The request cannot supply or broaden these deployment-time scopes.
    for rule in rules:
        if (
            rule.get("group_id") != gid
            or not key.startswith(rule.get("prefix", ""))
            or rule.get("object", key) != key
            or (rule.get("verify_only") and job["op"] == "upload")
            or ("until" in rule and time.time() >= rule["until"])
        ):
            continue
        owner = rule.get("owner_id")
        if (
            "bucket" not in rule
            and isinstance(owner, str)
            and re.fullmatch(r"[0-9]{1,32}", owner)
        ):
            break
        if (
            "owner_id" not in rule
            and rule.get("bucket") == bucket
            and u.netloc in hosts
        ):
            break
    else:
        raise Rejected("invalid_source")
    internal = f"{bucket}.tos-{region}.ivolces.com"
    host = internal if internal in hosts else u.hostname
    sts = [
        getattr(context, k, None)
        for k in ("access_key_id", "secret_access_key", "session_token")
    ]
    require(all(isinstance(x, str) and x for x in sts), "role_unavailable")
    try:
        # The SDK signs locally. Our existing HTTPS reader still pins the
        # exact host, enforces ranges/ETag and never follows redirects.
        import tos

        if owner:
            host = owned_host(sts, owner, bucket, region)
        client = tos.TosClientV2(
            sts[0],
            sts[1],
            "https://" + host.split(".", 1)[1],
            region,
            security_token=sts[2],
            dns_cache_time=0,
        )
        try:
            signed = client.pre_signed_url(
                tos.HttpMethodType.Http_Method_Get, bucket, key, expires=300
            ).signed_url
        finally:
            client.close()
    except Rejected:
        raise
    except Exception:  # noqa: BLE001 - redact third-party signing failures
        # Never log SDK errors: the exception may contain the signed URL.
        raise Rejected("role_unavailable") from None
    require(
        urlsplit(signed).hostname == host
        and unquote(urlsplit(signed).path) == "/" + key
    )
    return signed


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


@contextmanager
def source_range(host, path, deadline, headers):
    if host is None:
        with open_url(path, deadline, headers) as obj:
            yield obj
        return
    conn = http.client.HTTPSConnection(host, timeout=8)
    try:
        conn.request("GET", path, headers=headers)
        yield conn.getresponse()
    finally:
        conn.close()


class FullInspection(Exception):
    pass


def check_size(value):
    # Byte counts travel as signed int64 in the Go control protocol. Never
    # coerce floats or accept booleans, even for authenticated upload jobs.
    require(type(value) is int and value > 0 and value.bit_length() <= 63)


def inspect_mp4(host, path, deadline=None):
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
            with source_range(host, path, deadline, headers) as obj:
                if host is None:
                    if obj.status == 200:
                        with staged_public(obj, deadline) as (_, info):
                            raise FullInspection(info)
                    if obj.status in (400, 403, 405, 416) or (
                        obj.status == 206 and not strong_tag(obj)
                    ):
                        raise FullReadNeeded()
                require(obj.status < 500, "source_unavailable")
                require(obj.status == 206)
                match = re.fullmatch(
                    r"bytes (\d+)-(\d+)/(\d+)", obj.getheader("Content-Range", "")
                )
                require(match and int(match[1]) == at)
                total = int(match[3])
                check_size(total)
                tag = obj.getheader("ETag", "")
                require(0 < len(tag) <= 192 and not tag.startswith("W/"))
                require(not etag or (etag == tag and total == length))
                etag, length = tag, total
                offset = at
                window = obj.read(size)
                budget -= len(window)
        require(n <= len(window) - (at - offset))
        return window[at - offset : at - offset + n]

    read(0, 8)
    validate_mp4(read, length)
    return {"status": "ok", "size": length, "etag": etag}


def validate_mp4(read, length):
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


def strong_tag(obj):
    tag = obj.getheader("ETag", "")
    return tag if re.fullmatch(r'"[!#-~]{0,180}"', tag) else ""


def check_space(f, needed):
    # Temporary storage may be shared. Use current free space on the actual
    # backing filesystem, including for responses without Content-Length.
    fs = os.fstatvfs(f.fileno())
    require(fs.f_bavail * fs.f_frsize >= needed + SCRATCH_RESERVE, "storage_exhausted")


@contextmanager
def staged_public(obj, deadline, expected=None):
    # Support web servers that ignore Range or omit ETag or Content-Length.
    # Never send an unvalidated response body to the upload destination.
    check_status(obj.status, 200, "invalid_source")
    raw_size = obj.getheader("Content-Length")
    transfer = obj.getheader("Transfer-Encoding", "").lower()
    require(not transfer or (transfer == "chunked" and raw_size is None))
    if raw_size is not None:
        require(re.fullmatch(r"[0-9]{1,20}", raw_size))
        declared = int(raw_size)
        check_size(declared)
        require(expected is None or declared == expected)
        expected = declared
    size = 0
    digest = hashlib.sha256()
    with tempfile.TemporaryFile() as f:
        if expected is not None:
            check_space(f, expected)
        while True:
            require(time.monotonic() < deadline, "deadline")
            data = obj.read(
                CHUNK if expected is None else min(CHUNK, expected + 1 - size)
            )
            if not data:
                break
            size += len(data)
            check_size(size)
            require(expected is None or size <= expected)
            check_space(f, len(data))
            digest.update(data)
            require(f.write(data) == len(data), "storage_exhausted")
        require(expected is None or expected == size)
        budget = 8 << 20

        def read(at, n):
            nonlocal budget
            require(0 <= n <= budget and 0 <= at <= size - n)
            budget -= n
            f.seek(at)
            data = f.read(n)
            require(len(data) == n)
            return data

        validate_mp4(read, size)
        f.seek(0)
        yield f, {"status": "ok", "size": size, "etag": "sha256:" + digest.hexdigest()}


class FullReadNeeded(Exception):
    pass


def inspect_public(raw, deadline):
    # Use the TOS range parser on servers with a stable validator.
    try:
        return inspect_mp4(None, raw, deadline)
    except FullInspection as done:
        return done.args[0]
    except FullReadNeeded:
        with (
            open_url(raw, deadline, {}) as obj,
            staged_public(obj, deadline) as (_, info),
        ):
            return info


def check_status(status, expected, reason):
    if status == 413 and reason == "upload_failed":
        raise Rejected("too_large")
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


@contextmanager
def transfer_source(job, hosts, deadline):
    size = job["size"]
    if "public_group_id" in job:
        tag = job["etag"]
        headers = {} if tag.startswith("sha256:") else {"If-Match": tag}
        with open_url(job["source"], deadline, headers) as obj:
            if headers:
                require(strong_tag(obj) == tag)
            with staged_public(obj, deadline, expected=size) as (f, info):
                require(info["size"] == size and (headers or info["etag"] == tag))
                yield f
        return
    src_host, src_path = endpoint(job["source"], hosts)
    src = http.client.HTTPSConnection(src_host, timeout=20)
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
        yield obj
    finally:
        src.close()


def put_once(job, hosts, deadline):
    verify = job["op"] == "verify"
    if verify:
        require(
            ("iam_group_id" in job or "public_group_id" in job)
            and "destination" not in job
            and "headers" not in job
        )
    else:
        dst_host, dst_path = endpoint(job["destination"])
    size = job["size"]
    check_size(size)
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
    dst = None
    try:
        with transfer_source(job, hosts, deadline) as obj:
            if not verify:
                dst = http.client.HTTPSConnection(dst_host, timeout=30)
                dst.request("PUT", dst_path, headers=headers)
                wait_continue(dst.sock)
            digest = hashlib.sha256()
            sent = 0
            while sent < size:
                require(time.monotonic() < deadline, "deadline")
                part = obj.read(min(size - sent, CHUNK))
                if not part:
                    raise EOFError()
                if dst is not None:
                    dst.send(part)
                digest.update(part)
                sent += len(part)
            if dst is not None:
                reply = dst.getresponse()
                check_status(reply.status, 201, "upload_failed")
            return {
                "status": "ok",
                "size": sent,
                "sha256": digest.hexdigest(),
                "etag": job["etag"],
            }
    finally:
        if dst is not None:
            dst.close()


def execute(job, hosts, probe_host, rules=(), context=None, public_groups=()):
    deadline = time.monotonic() + 172
    attempts = 0
    original = job
    while attempts < 3:
        attempts += 1
        try:
            source_hosts = hosts
            # Only authenticated gateway jobs can assert a verified platform.
            # A platform assertion is never valid for signed TOS or IAM jobs.
            if "public_platform" in job:
                require(
                    job["public_platform"] == "openai" and "public_group_id" in job
                )
            if "public_group_id" in job:
                gid = job["public_group_id"]
                require(
                    type(gid) is int
                    and gid > 0
                    and (gid in public_groups or job.get("public_platform") == "openai")
                )
                require(
                    "iam_group_id" not in job
                    and job["op"] in ("inspect", "verify", "upload")
                )
            elif "iam_group_id" in job:
                # Sign separately for each invocation. Never return the URL.
                job = {
                    **original,
                    "source": iam_source(original, hosts, rules, context),
                }
                # Never widen the allowlist for client-signed jobs.
                source_hosts = {urlsplit(job["source"]).hostname}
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
                if "public_group_id" in job:
                    result = inspect_public(job["source"], deadline)
                else:
                    result = inspect_mp4(*endpoint(job["source"], source_hosts))
            elif job["op"] in ("upload", "verify"):
                result = put_once(job, source_hosts, deadline)
            else:
                raise Rejected("invalid_source")
            return {**result, "attempts": attempts}
        except Rejected as exc:
            return {"status": str(exc), "attempts": attempts}
        except (ValueError, UnicodeError, struct.error):
            return {"status": "invalid_source", "attempts": attempts}
        except ssl.SSLCertVerificationError:
            break
        except (OSError, EOFError, http.client.HTTPException) as exc:
            if isinstance(exc, OSError) and exc.errno in (
                errno.ENOSPC,
                errno.EDQUOT,
                errno.EFBIG,
            ):
                return {"status": "storage_exhausted", "attempts": attempts}
            if attempts == 3 or deadline - time.monotonic() < 35:
                break
            time.sleep(0.4 * attempts)
    return {"status": "network_error", "attempts": attempts}


def handler(event, context):
    # Never include exceptions, events, signed links or response bodies in logs.
    try:
        cfg = json.loads((ROOT / "runtime.json").read_bytes())
        msg = envelope(event)
        key = base64.b64decode(
            cfg["iam_key" if msg.get("iam") else "key"], validate=True
        )
        if len(key) != 32 or (msg.get("iam") and key == base64.b64decode(cfg["key"])):
            raise ValueError()
        nonce, job = unpack(msg, key)
        result = execute(
            job,
            set(cfg["hosts"]),
            cfg["probe_host"],
            cfg.get("iam_rules", ()),
            context,
            cfg.get("public_group_ids", ()),
        )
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
