# HTTP BitTorrent tracker for the integration tests (scripts/test-matrix.sh runs it inside the qBittorrent
# container): it answers every announce with no peer and a one hour interval, and records it as an empty file
# of a spool directory named <hex of the raw request target, cut before the info_hash parameter>.<hex info
# hash>.<counter>, so that the test can see through the WebAPI (app/getDirectoryContent) which tracker URLs
# were announced to, for which torrent.
# Usage: python3 tracker.py <host:port> <spool directory>

import http.server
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
        body = b'd8:intervali3600e5:peers0:e'
        self.send_response(200)
        self.send_header('Content-Type', 'text/plain')
        self.send_header('Content-Length', str(len(body)))
        self.end_headers()
        self.wfile.write(body)

    def log_message(self, *args):
        pass


http.server.ThreadingHTTPServer((host, int(port)), Handler).serve_forever()
