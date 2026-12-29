"""Offline protocol, MP4 range and whole-file transfer checks."""

import base64
import hashlib
import io
import json
import os
import struct
import time
import unittest
from unittest.mock import Mock, patch
from urllib.parse import quote, urlsplit

import index as worker

HOST = "demo.tos-cn-beijing.ivolces.com"
SOURCE = f"https://{HOST}/test.mp4?X-Tos-Signature=example"
DEST = "https://upload.oaiusercontent.com/clip.mp4?sig=test"


def box(name, payload):
    return struct.pack(">I4s", 8 + len(payload), name) + payload


def clip(kind=b"vide"):
    track = box(b"hdlr", bytes(8) + kind)
    return (
        box(b"ftyp", b"isom" + bytes(4))
        + box(b"mdat", bytes(worker.CHUNK + 5))
        + box(b"moov", box(b"trak", box(b"mdia", track)))
    )


def response(status, headers, data=b""):
    r = Mock(status=status)
    r.getheader.side_effect = headers.get
    r.read.side_effect = io.BytesIO(data).read
    conn = Mock()
    conn.getresponse.return_value = r
    return conn


class RelayTest(unittest.TestCase):
    @patch("tos.TosClientV2.list_buckets")
    def test_owned_buckets(self, listing):
        context = Mock(
            access_key_id="example", secret_access_key="unused", session_token="temp"
        )
        owner = "12345678"
        rule = {"group_id": 7, "owner_id": owner}
        hosts = {HOST}
        job = {
            "op": "inspect",
            "iam_group_id": 7,
            "source": "https://new-bucket.tos-cn-beijing.volces.com/movie.mp4",
        }
        listing.return_value.owner.id = owner
        listing.return_value.buckets = []
        # The next request picks up a newly created bucket without deployment.
        with self.assertRaises(worker.Rejected):
            worker.iam_source(job, hosts, [rule], context)
        item = Mock(
            location="cn-beijing",
            intranet_endpoint="tos-cn-beijing.ivolces.com",
            extranet_endpoint="tos-cn-beijing.volces.com",
        )
        item.name = "new-bucket"
        listing.return_value.buckets = [item]
        with patch("index.inspect_mp4", return_value={"status": "ok"}) as inspect:
            result = worker.execute(job, hosts, "", [rule], context)
            self.assertEqual(result["status"], "ok")
            self.assertEqual(
                inspect.call_args.args[0], "new-bucket.tos-cn-beijing.ivolces.com"
            )
        self.assertEqual(hosts, {HOST})
        with self.assertRaises(worker.Rejected):
            worker.endpoint(job["source"] + "?X-Tos-Signature=test", hosts)
        for invalid in [
            {**rule, "owner_id": "87654321"},
            {**rule, "owner_id": "*"},
            {**rule, "group_id": 8},
            {**rule, "prefix": "different/"},
            {**rule, "bucket": "new-bucket"},
            {**rule, "until": 1},
        ]:
            with self.assertRaises(worker.Rejected):
                worker.iam_source(job, hosts, [invalid], context)
        foreign = {**job, "source": job["source"].replace("cn-beijing", "cn-guangzhou")}
        with self.assertRaises(worker.Rejected):
            worker.iam_source(foreign, hosts, [rule], context)
        item.location = "cn-guangzhou"
        item.extranet_endpoint = "untrusted.example.org"
        with self.assertRaises(worker.Rejected):
            worker.iam_source(foreign, hosts, [rule], context)
        item.extranet_endpoint = "tos-cn-guangzhou.volces.com"
        signed = worker.iam_source(foreign, hosts, [rule], context)
        self.assertEqual(
            urlsplit(signed).hostname, "new-bucket.tos-cn-guangzhou.volces.com"
        )
        # No stale grants across the inspect/upload boundary or on a failed lookup.
        listing.return_value.buckets = []
        upload = {**foreign, "op": "upload"}
        with patch("index.put_once") as put:
            self.assertEqual(
                worker.execute(upload, hosts, "", [rule], context)["status"],
                "invalid_source",
            )
            listing.side_effect = OSError("private details")
            self.assertEqual(
                worker.execute(upload, hosts, "", [rule], context)["status"],
                "role_unavailable",
            )
            put.assert_not_called()

    def test_iam_read_only(self):
        context = Mock(
            access_key_id="example",
            secret_access_key="dummy",
            session_token="temporary",
        )
        public = HOST.replace(".ivolces.", ".volces.")
        name = "clips/样片 1.mp4"
        url = "https://" + public + "/" + quote(name)
        rule = {"group_id": 5, "bucket": "demo", "object": name, "verify_only": True}
        job = {"op": "inspect", "source": url, "iam_group_id": 5}
        hosts = {public, HOST}
        signed = worker.iam_source(job, hosts, [rule], context)
        self.assertEqual(urlsplit(signed).hostname, HOST)
        self.assertIn("X-Tos-Signature=", signed)
        self.assertIn("X-Tos-Security-Token=", signed)
        with self.assertRaises(worker.Rejected):
            worker.iam_source(job, hosts, [rule], None)
        for invalid in (
            [],
            [{**rule, "until": 1}],
            [{**rule, "group_id": 6}],
            [{**rule, "bucket": "other"}],
            [{**rule, "object": "another.mp4"}],
        ):
            with self.assertRaises(worker.Rejected):
                worker.iam_source(job, hosts, invalid, context)
        for invalid in (
            {**job, "op": "upload"},
            {**job, "source": url + "?X-Tos-Signature=stale"},
            {**job, "source": url + "?"},
            {**job, "source": url.replace("clips/", "%2e%2e/")},
            {**job, "source": url.replace("clips/", "clips%2F")},
        ):
            with self.assertRaises(worker.Rejected):
                worker.iam_source(invalid, hosts, [rule], context)
        data = clip()
        src = response(200, {"ETag": "etag", "Content-Length": str(len(data))}, data)
        with patch("index.http.client.HTTPSConnection", return_value=src) as connect:
            out = worker.execute(
                {**job, "op": "verify", "etag": "etag", "size": len(data)},
                hosts,
                "",
                [rule],
                context,
            )
            self.assertEqual(out["sha256"], hashlib.sha256(data).hexdigest())
            self.assertEqual(connect.call_count, 1)
            self.assertEqual(connect.call_args.args[0], HOST)
            self.assertEqual(src.request.call_args.args[0], "GET")
            self.assertNotIn("source", out)
            self.assertNotIn("temporary", str(out))

    def test_iam_requires_independent_key_and_permission(self):
        key = os.urandom(32)
        for iam, job in [(False, {"iam_group_id": 5}), (True, {})]:
            c = worker.AES.new(key, worker.AES.MODE_GCM, nonce=os.urandom(12))
            c.update(worker.PROTOCOL)
            data, tag = c.encrypt_and_digest(
                json.dumps(
                    {**job, "op": "inspect", "expires": int(time.time()) + 40}
                ).encode()
            )
            event = {"box": base64.b64encode(c.nonce + data + tag).decode(), "iam": iam}
            with self.assertRaises(ValueError):
                worker.unpack(event, key)

    def test_auth_expiry_replay(self):
        key = os.urandom(32)

        def event(delta):
            c = worker.AES.new(key, worker.AES.MODE_GCM, nonce=os.urandom(12))
            c.update(worker.PROTOCOL)
            data, tag = c.encrypt_and_digest(
                json.dumps(
                    {"op": "health", "expires": int(time.time()) + delta}
                ).encode()
            )
            return {
                "body": json.dumps(
                    {"box": base64.b64encode(c.nonce + data + tag).decode()}
                )
            }

        job = event(50)
        with self.assertRaises(ValueError):
            worker.unpack(job, os.urandom(32))
        self.assertEqual(worker.unpack(job, key)[1]["op"], "health")
        for bad in (job, event(-1), event(500), {"method": "GET", **event(50)}):
            with self.assertRaises(ValueError):
                worker.unpack(bad, key)

    def test_links(self):
        for s in (
            SOURCE.split("?")[0],
            SOURCE.replace(HOST, "127.0.0.1"),
            SOURCE.replace("https", "http"),
            SOURCE + "&x-tos-process=video",
            SOURCE.replace(HOST, "user@" + HOST),
        ):
            with self.assertRaises(worker.Rejected):
                worker.endpoint(s, {HOST})
        with self.assertRaises(worker.Rejected):
            worker.endpoint(DEST.replace(".com/", ".com.invalid/"))

    @patch("index.http.client.HTTPSConnection")
    def test_tail_metadata(self, connect):
        for kind, expected in [(b"vide", "ok"), (b"soun", "invalid_source")]:
            data = clip(kind)
            pos = data.index(b"moov") - 4

            def partial(start, data=data):
                end = min(len(data), start + 65536)
                return response(
                    206,
                    {
                        "Content-Range": f"bytes {start}-{end - 1}/{len(data)}",
                        "ETag": "v1",
                    },
                    data[start:end],
                )

            tail = partial(pos)
            connect.side_effect = [partial(0), tail]
            out = worker.execute({"op": "inspect", "source": SOURCE}, {HOST}, "")
            self.assertEqual(out["status"], expected)
            headers = tail.request.call_args.kwargs["headers"]
            self.assertEqual(headers["If-Match"], "v1")
            self.assertTrue(headers["Range"].startswith(f"bytes={pos}-"))
        connect.side_effect = [
            response(206, {"Content-Range": f"bytes 0-20/{worker.LIMIT + 1}"})
        ]
        self.assertEqual(
            worker.execute({"op": "inspect", "source": SOURCE}, {HOST}, "")["status"],
            "too_large",
        )

    @patch("index.http.client.HTTPSConnection")
    def test_stream(self, connect):
        data = clip()
        job = {
            "op": "upload",
            "source": SOURCE,
            "destination": DEST,
            "etag": "v1",
            "size": len(data),
        }
        for status, etag in ((302, "v1"), (200, "changed"), (200, "v1")):
            src = response(
                status, {"ETag": etag, "Content-Length": str(len(data))}, data
            )
            dst = response(201, {})
            dst.sock.recv.return_value = b"HTTP/1.1 100 Continue\r\n\r\n"
            connect.side_effect = [src, dst]
            out = worker.execute(job, {HOST}, "")
            if status != 200 or etag != "v1":
                self.assertEqual(out["status"], "invalid_source")
                dst.request.assert_not_called()
                continue
            self.assertEqual(out["sha256"], hashlib.sha256(data).hexdigest())
            self.assertEqual(
                dst.request.call_args.kwargs["headers"]["if-none-match"], "*"
            )
            self.assertEqual(dst.send.call_count, 2)
            self.assertEqual(b"".join(c.args[0] for c in dst.send.call_args_list), data)
            src.close.assert_called_once()
            dst.close.assert_called_once()

    @patch("index.time.sleep")
    @patch("index.put_once")
    def test_retry_budget(self, put, sleep):
        put.side_effect = [TimeoutError(), ConnectionError(), {"status": "ok"}]
        self.assertEqual(
            worker.execute({"op": "upload"}, {HOST}, ""),
            {"status": "ok", "attempts": 3},
        )
        put.side_effect = TimeoutError()
        self.assertEqual(
            worker.execute({"op": "upload"}, {HOST}, ""),
            {"status": "network_error", "attempts": 3},
        )
        put.side_effect = worker.ssl.SSLCertVerificationError()
        self.assertEqual(worker.execute({"op": "upload"}, {HOST}, "")["attempts"], 1)
