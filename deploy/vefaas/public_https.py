"""Public MP4 transport. No SDK credentials, ambient proxies or implicit redirects."""

import http.client
import ipaddress
import re
import socket
import ssl
import time
from contextlib import contextmanager
from urllib.parse import quote, urljoin, urlsplit


class Rejected(Exception):
    pass


def require(ok, reason="invalid_source"):
    if not ok:
        raise Rejected(reason)


# Explicit exclusions also cover special ranges missing in older ipaddress versions.
_SPECIAL = tuple(
    ipaddress.ip_network(cidr)
    for cidr in (
        "0.0.0.0/8",
        "100.64.0.0/10",
        "168.63.129.16/32",
        "192.0.0.0/24",
        "192.88.99.0/24",
        "198.18.0.0/15",
        "2001::/23",
        "2002::/16",
        "3fff::/20",
    )
)
_LABEL = re.compile(r"[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?")


def public_ip(value):
    ip = ipaddress.ip_address(value)
    require(ip.is_global and not ip.is_multicast and not ip.is_reserved)
    if ip.version == 6:
        require(ip.packed[0] & 0xE0 == 0x20 and not ip.scope_id)
    require(not any(ip in net for net in _SPECIAL))
    return ip


def parse_source(raw):
    require(isinstance(raw, str) and 0 < len(raw) <= 8192)
    require(not re.search(r"[\x00-\x20\x7f#\\\\]", raw))
    u = urlsplit(raw)
    host = u.hostname
    require(u.scheme == "https" and host and len(host) <= 253 and u.username is None)
    require("%" not in host and not u.netloc.endswith(":") and u.port != 0)
    # Keep reserved storage origins out of the public path, including redirects.
    require(not host.endswith((".localhost", ".local", ".internal", ".ivolces.com")))
    require(not (".tos-" in host and host.endswith(".volces.com")))
    try:
        ipaddress.ip_address(host)
    except ValueError:
        require("." in host and all(_LABEL.fullmatch(s) for s in host.split(".")))
        require(not host.rsplit(".", 1)[1].isdigit())
    else:
        public_ip(host)
    path = quote(u.path or "/", safe="/%:@!$&'()*+,;=-._~")
    if u.query:
        path += "?" + quote(u.query, safe="/?%:@!$&'()*+,;=-._~[]")
    return host, u.port or 443, path


def connect(host, port, deadline):
    # Resolve once and reject mixed public/private answers before opening a socket.
    # A numeric sockaddr is pinned for the connection. TLS still checks the name.
    name = host if ":" in host or host.rsplit(".", 1)[-1].isdigit() else host + "."
    answers = socket.getaddrinfo(
        name, port, type=socket.SOCK_STREAM, proto=socket.IPPROTO_TCP
    )
    require(answers)
    for family, _, _, _, address in answers:
        require(family in (socket.AF_INET, socket.AF_INET6) and address[1] == port)
        public_ip(address[0])

    tls = ssl.create_default_context()
    for family, kind, proto, _, address in answers[:8]:
        remaining = deadline - time.monotonic()
        require(remaining > 0, "deadline")
        sock = socket.socket(family, kind, proto)
        try:
            sock.settimeout(min(8, remaining))
            sock.connect(address)
            peer = sock.getpeername()
            require(
                public_ip(peer[0]) == ipaddress.ip_address(address[0])
                and peer[1] == port
            )
            conn = http.client.HTTPSConnection(host, port, timeout=20, context=tls)
            conn.auto_open = False
            conn.sock = tls.wrap_socket(sock, server_hostname=host)
            conn.sock.settimeout(20)
            return conn
        except ssl.SSLCertVerificationError:
            raise
        except OSError:
            continue
        finally:
            sock.close()  # after wrap_socket the SSLSocket owns the descriptor
    raise ConnectionError()


@contextmanager
def open_url(raw, deadline, headers):
    for hop in range(4):
        host, port, path = parse_source(raw)
        conn = connect(host, port, deadline)
        try:
            # No credentials, cookies, destination headers or Referer on any hop.
            conn.request(
                "GET", path, headers={"Accept-Encoding": "identity", **headers}
            )
            with conn.getresponse() as res:
                if res.status in (301, 302, 303, 307, 308):
                    location = res.getheader("Location")
                    require(
                        hop < 3
                        and location
                        and not re.search(r"[\x00-\x20\x7f#\\\\]", location)
                    )
                    raw = urljoin(raw, location)
                    continue
                require(res.status < 500, "source_unavailable")
                require(
                    res.getheader("Content-Encoding", "identity").lower() == "identity"
                )
                yield res
                return
        finally:
            conn.close()
