"""Offline large-object checks. No credentials, media files or network access."""

import errno
import hashlib
import os
import struct
import time
import unittest
from unittest.mock import patch

import index as worker
from test_index import DEST, HOST, SOURCE, box, response
from test_public_https import INSPECT, reply, run_job


def layout(size):
    ftyp = box(b"ftyp", b"isom" + bytes(4))
    moov = box(b"moov", box(b"trak", box(b"mdia", box(b"hdlr", bytes(8) + b"vide"))))
    mdat = struct.pack(">I4sQ", 1, b"mdat", size - len(ftyp) - len(moov))
    return ftyp + mdat, moov


class LargeRelayTest(unittest.TestCase):
    def test_64bit_tail_index(self):
        size = (5 << 30) + 17
        start, end = layout(size)
        pos = size - len(end)
        first = start.ljust(65536, b"\0")
        ranges = [
            response(
                206,
                {
                    "Content-Range": f"bytes {at}-{at + len(buf) - 1}/{size}",
                    "ETag": '"v1"',
                },
                buf,
            )
            for at, buf in [(0, first), (pos, end)]
        ]
        with patch("index.http.client.HTTPSConnection", side_effect=ranges):
            info = worker.execute({"op": "inspect", "source": SOURCE}, {HOST}, "")
        self.assertEqual(info["size"], size)
        self.assertTrue(
            ranges[1]
            .request.call_args.kwargs["headers"]["Range"]
            .startswith(f"bytes={pos}-")
        )

    def test_invalid_size_never_opens_connections(self):
        with patch("index.http.client.HTTPSConnection") as connect:
            for size in (0, -1, True, "20", 12.0, 1 << 63):
                job = {
                    "source": SOURCE,
                    "destination": DEST,
                    "op": "upload",
                    "size": size,
                    "etag": "v1",
                }
                self.assertEqual(
                    worker.execute(job, {HOST}, "")["status"], "invalid_source"
                )
            connect.assert_not_called()

    def test_space_pressure_does_not_retry_or_open_destination(self):
        job = {
            **INSPECT,
            "op": "upload",
            "size": 512,
            "destination": DEST,
            "etag": '"v1"',
        }
        with (
            patch("public_https.connect", return_value=reply(200, ETag='"v1"')),
            patch("index.http.client.HTTPSConnection") as dst,
            patch(
                "index.tempfile.TemporaryFile",
                side_effect=OSError(errno.ENOSPC, "full"),
            ),
        ):
            self.assertEqual(
                run_job(job), {"status": "storage_exhausted", "attempts": 1}
            )
            dst.assert_not_called()

    def test_changed_chunked_source_stops_at_expected_size(self):
        data = reply(200, b"a" * 400, **{"Transfer-Encoding": "chunked"}).getresponse()
        with (
            self.assertRaises(worker.Rejected),
            worker.staged_public(data, time.monotonic() + 10, expected=100),
        ):
            self.fail("accepted oversize reply")
        data.read.assert_called_once_with(101)

    def test_upload_host_rejects_large_file(self):
        with self.assertRaisesRegex(worker.Rejected, "too_large"):
            worker.check_status(413, 201, "upload_failed")

    @unittest.skipUnless(
        os.getenv("SUB2_TEST_LARGE_RELAY") == "1",
        "opt in to writing 600 MiB of scratch data",
    )
    def test_full_600_mib_transfers(self):
        size = (600 << 20) + 73
        head, tail = layout(size)
        block = bytes(worker.CHUNK)
        source_hash = hashlib.sha256()

        def stream():
            yield head
            remaining = size - len(head) - len(tail)
            while remaining:
                chunk = block[: min(remaining, len(block))]
                yield chunk
                remaining -= len(chunk)
            yield tail

        for part in stream():
            source_hash.update(part)
        for public in (False, True):
            with self.subTest(public=public):
                chunks = iter(stream())

                def read(n, chunks=chunks):
                    data = next(chunks, b"")
                    self.assertLessEqual(len(data), n)
                    self.assertLessEqual(n, worker.CHUNK)
                    return data

                tag = '"version"'
                dst = response(201, {})
                dst.sock.recv.return_value = b"HTTP/1.1 100 Continue\r\n\r\n"
                sent = hashlib.sha256()
                dst.send = sent.update
                job = {
                    **(INSPECT if public else {"source": SOURCE}),
                    "op": "upload",
                    "size": size,
                    "destination": DEST,
                    "etag": tag,
                }
                if public:
                    src = reply(200, ETag=tag, **{"Transfer-Encoding": "chunked"})
                else:
                    src = response(200, {"ETag": tag, "Content-Length": str(size)})
                src.getresponse().read = read
                with (
                    patch("public_https.connect", return_value=src),
                    patch(
                        "index.http.client.HTTPSConnection",
                        side_effect=[dst] if public else [src, dst],
                    ),
                ):
                    out = run_job(job) if public else worker.execute(job, {HOST}, "")
                self.assertEqual(out["status"], "ok")
                self.assertEqual(out["size"], size)
                self.assertEqual(out["sha256"], source_hash.hexdigest())
                self.assertEqual(sent.hexdigest(), source_hash.hexdigest())
                self.assertEqual(
                    dst.request.call_args.kwargs["headers"]["content-length"], str(size)
                )
