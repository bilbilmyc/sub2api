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
