# HTTP BitTorrent tracker for the integration tests (scripts/test-matrix.sh runs it inside the qBittorrent
# container). It answers every announce with the other peers that announced the same info hash (compact format,
# without the peers that announced event=stopped) and a one hour interval: the seeding qBittorrent instance of the
# test setup is found this way, so the test torrents download from it, never from the public swarm. It also
# records each announce as an empty file of a spool directory named <hex of the raw request target, cut before
# the info_hash parameter>.<hex info hash>.<counter>, so that the test can see through the WebAPI
# (app/getDirectoryContent) which tracker URLs were announced to, for which torrent.
# Usage: python3 tracker.py <host:port> <spool directory>

import http.server
import ipaddress
import itertools
import os
import sys
import threading
import urllib.parse

host, port = sys.argv[1].rsplit(':', 1)
spool = sys.argv[2]
os.makedirs(spool, exist_ok=True)
counter = itertools.count()
lock = threading.Lock()
swarms = {}  # info hash -> {peer id: (ip, port)}


def bencode(value):
    if isinstance(value, int):
        return b'i%de' % value
    if isinstance(value, bytes):
        return b'%d:%s' % (len(value), value)
    return b'd' + b''.join(bencode(key) + bencode(item) for key, item in sorted(value.items())) + b'e'


class Handler(http.server.BaseHTTPRequestHandler):
    def do_GET(self):
        # the request line is decoded as latin-1: encoding back gives the raw bytes sent by the client
        target = self.path
        info_hash = b''
        cut = target.find('info_hash=')
        if cut > 0:
            info_hash = urllib.parse.unquote_to_bytes(target[cut + len('info_hash='):].split('&', 1)[0])
            target = target[:cut - 1]
        with lock:
            number = next(counter)
        name = '%s.%s.%d' % (target.encode('latin-1', 'replace')[:100].hex(), info_hash.hex(), number)
        open(os.path.join(spool, name), 'w').close()
        # the peer list (binary values: decoded by hand, parse_qs would decode them as UTF-8)
        params = {}
        for field in urllib.parse.urlsplit(self.path).query.split('&'):
            key, _, value = field.partition('=')
            params[key] = urllib.parse.unquote_to_bytes(value)
        peer_id, ip = params.get('peer_id', b''), self.client_address[0]
        peers = b''
        with lock:
            swarm = swarms.setdefault(info_hash, {})
            if params.get('event') == b'stopped':
                swarm.pop(peer_id, None)
            elif params.get('port', b'').isdigit():
                swarm[peer_id] = (ip, int(params['port']))
            for other, (other_ip, other_port) in swarm.items():
                if other != peer_id and ipaddress.ip_address(other_ip).version == 4:
                    peers += ipaddress.ip_address(other_ip).packed + other_port.to_bytes(2, 'big')
        body = bencode({b'interval': 3600, b'min interval': 60, b'peers': peers})
        self.send_response(200)
        self.send_header('Content-Type', 'text/plain')
        self.send_header('Content-Length', str(len(body)))
        self.end_headers()
        self.wfile.write(body)

    def log_message(self, *args):
        pass


http.server.ThreadingHTTPServer((host, int(port)), Handler).serve_forever()
