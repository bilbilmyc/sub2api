"""Offline checks: all DNS, TLS, source and destination traffic is simulated."""

import hashlib
import io
import socket
import time
import unittest
from unittest.mock import MagicMock, patch

import index as worker
import public_https as public
from test_index import DEST, clip, response

URL = "https://files.example.org:8443/file?id=example"
INSPECT = {"op": "inspect", "source": URL, "public_group_id": 7}


def reply(status, data=b"", **headers):
    obj = MagicMock(status=status)
    obj.__enter__.return_value = obj
    obj.getheader.side_effect = headers.get
    obj.read.side_effect = io.BytesIO(data).read
    conn = MagicMock()
    conn.getresponse.return_value = obj
    return conn


def run_job(job):
    return worker.execute(job, set(), "", public_groups=[7])


class PublicTest(unittest.TestCase):
    def test_group_gate(self):
        with patch("public_https.connect") as dial:
            for gid in (True, "7", 8, None, -1):
                self.assertEqual(
                    run_job({**INSPECT, "public_group_id": gid})["status"],
                    "invalid_source",
                )
            self.assertEqual(
                worker.execute(INSPECT, set(), "")["status"], "invalid_source"
            )
            self.assertEqual(
                run_job({**INSPECT, "iam_group_id": 7})["status"], "invalid_source"
            )
            self.assertEqual(
                run_job({"op": "inspect", "source": URL})["status"], "invalid_source"
            )
            dial.assert_not_called()

    def test_authenticated_openai_group(self):
        job = {**INSPECT, "public_group_id": 9999, "public_platform": "openai"}
        with patch("index.inspect_public", return_value={"status": "ok"}) as inspect:
            self.assertEqual(run_job(job)["status"], "ok")
            inspect.assert_called_once()
        with patch("public_https.connect") as dial:
            for invalid in (
                {**job, "public_group_id": True},
                {**job, "public_group_id": 0},
                {**job, "public_platform": "composite"},
                {**job, "iam_group_id": 7},
                {**job, "source": "https://demo.tos-cn-beijing.volces.com/a.mp4"},
                {"op": "inspect", "source": URL, "public_platform": "openai"},
            ):
                self.assertEqual(run_job(invalid)["status"], "invalid_source")
            dial.assert_not_called()

    def test_local_and_redirects(self):
        rejected = [
            "http://files.example.org/a",
            "https://user@example.org/file",
            "https://localhost/a",
            "https://[::1]/clip",
            "https://[::ffff:127.0.0.1]/a",
            "https://192.168.1.9:5001/a",
            "https://169.254.169.254/a",
            "https://100.64.0.1/a",
            "https://198.18.0.1/file",
            "https://a.tos-cn-beijing.ivolces.com/a",
            "https://a.tos-cn-beijing.volces.com/a",
            "https://[2001:db8::2]/a",
            "https://example.org:0/clip",
            "https://example.org/a#x",
        ]
        for url in rejected:
            with self.assertRaises((public.Rejected, ValueError)):
                public.parse_source(url)
            with patch(
                "public_https.connect", return_value=reply(302, Location=url)
            ) as connect:
                self.assertEqual(run_job(INSPECT)["status"], "invalid_source")
                connect.assert_called_once()
        with patch(
            "public_https.connect", return_value=reply(307, Location="/again")
        ) as dial:
            self.assertEqual(run_job(INSPECT)["status"], "invalid_source")
            self.assertEqual(dial.call_count, 4)

    def test_pinned_dns_and_tls(self):
        addr = (
            socket.AF_INET,
            socket.SOCK_STREAM,
            socket.IPPROTO_TCP,
            "",
            ("93.184.216.34", 8443),
        )
        private = (*addr[:4], ("10.0.0.1", 8443))
        with (
            patch(
                "public_https.socket.getaddrinfo", return_value=[addr, private]
            ) as dns,
            patch("public_https.socket.socket") as raw,
            patch("public_https.ssl.create_default_context") as tls,
        ):

            def connect():
                return public.connect("files.example.org", 8443, time.monotonic() + 10)

            with self.assertRaises(public.Rejected):
                connect()
            raw.assert_not_called()
            dns.return_value = [addr]
            raw.return_value.getpeername.return_value = private[-1]
            with self.assertRaises(public.Rejected):
                connect()
            tls.return_value.wrap_socket.assert_not_called()
            raw.return_value.getpeername.return_value = addr[-1]
            dns.reset_mock()
            conn = connect()
            dns.assert_called_once()
            raw.return_value.connect.assert_called_with(addr[-1])
            tls.return_value.wrap_socket.assert_called_once_with(
                raw.return_value, server_hostname="files.example.org"
            )
            self.assertFalse(conn.auto_open)

    @patch("public_https.connect")
    def test_direct_and_partial(self, dial):
        data = clip()
        tag = '"v1"'

        def part(at):
            buf = data[at : at + 65536]
            return reply(
                206,
                buf,
                **{
                    "Content-Range": f"bytes {at}-{at + len(buf) - 1}/{len(data)}",
                    "ETag": tag,
                },
            )

        first = reply(302, Location="https://download.example.org/path?access=short")
        cdn = part(0)
        dial.side_effect = [first, cdn, part(data.index(b"moov") - 4)]
        out = run_job(INSPECT)
        self.assertEqual(out["size"], len(data))
        self.assertEqual(out["etag"], tag)
        self.assertEqual(cdn.request.call_args.args, ("GET", "/path?access=short"))
        self.assertEqual(
            set(cdn.request.call_args.kwargs["headers"]), {"Range", "Accept-Encoding"}
        )
        self.assertNotIn("access", str(out))
        job = {
            **INSPECT,
            "op": "upload",
            "destination": DEST,
            "size": len(data),
            "etag": tag,
        }
        dst = response(201, {})
        dst.sock.recv.return_value = b"HTTP/1.1 100 Continue\r\n\r\n"
        with patch("index.http.client.HTTPSConnection", return_value=dst):
            dial.side_effect = [
                reply(200, data, ETag='"other"'),
                reply(200, b"not a video", ETag=tag),
                reply(200, data, ETag=tag),
            ]
            for _ in range(2):
                self.assertEqual(run_job(job)["status"], "invalid_source")
                dst.request.assert_not_called()
            self.assertEqual(run_job(job)["sha256"], hashlib.sha256(data).hexdigest())
            self.assertEqual(b"".join(c.args[0] for c in dst.send.call_args_list), data)
            self.assertNotIn("access", str(dst.request.call_args))

    @patch("public_https.connect")
    def test_no_ranges_or_validator(self, dial):
        data = clip()
        full = reply(200, data, **{"Transfer-Encoding": "chunked"})
        dial.side_effect = [
            full,
            reply(206),
            reply(200, data),
            reply(200, data),
            reply(200, data.replace(b"isom", b"iso2")),
        ]
        info = run_job(INSPECT)
        self.assertEqual(info["etag"], "sha256:" + hashlib.sha256(data).hexdigest())
        self.assertEqual(run_job(INSPECT), info)
        job = {**INSPECT, "size": len(data), "etag": info["etag"], "op": "verify"}
        self.assertEqual(run_job(job)["status"], "ok")
        self.assertEqual(run_job(job)["status"], "invalid_source")

    @patch("public_https.connect")
    def test_bounds_and_content(self, dial):
        for bad in [
            reply(200, b"<html>Login</html>"),
            reply(200, clip(b"soun")),
            reply(200, clip(), **{"Content-Encoding": "gzip"}),
            reply(200, clip(), **{"Content-Length": "5"}),
            reply(401),
        ]:
            dial.return_value = bad
            self.assertEqual(run_job(INSPECT)["status"], "invalid_source")
        with patch("index.os.fstatvfs") as fs:
            fs.return_value.f_frsize = 1
            fs.return_value.f_bavail = worker.SCRATCH_RESERVE + 1024
            for bad in [reply(200, clip()), reply(200, **{"Content-Length": "1025"})]:
                dial.return_value = bad
                self.assertEqual(run_job(INSPECT)["status"], "storage_exhausted")
