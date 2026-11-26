# HTTP server of the integration test fixtures (scripts/test-matrix.sh runs it inside the qBittorrent container):
# the .torrent files of testdata/fixtures.py, generated .torrent files and RSS feeds, so that no test downloads
# anything from the internet. The URLs it writes in its feeds start with the Host header of the request.
# Usage: python3 fixture_server.py <host:port> <torrents directory>
#   GET /torrents/<name>.torrent    a file of the torrents directory
#   GET /generated/<name>.torrent   the .torrent file of a single 16 bytes file named <name>, without data anywhere
#                                   (the same bytes as generatedTorrentFile in the Go tests)
#   GET /feeds/static.xml           a fixed RSS 2.0 feed: three items, one with a dc:creator element, one with an
#                                   <isRead> element (the server keeps it as the text "yes")
#   GET /feeds/growing/<token>.xml  a feed with one more item each time it is fetched (items 1 to n at the n-th
#                                   fetch of that token, newest first, and a new lastBuildDate), each item linking
#                                   /generated/qbtapi-rss-<token>-<i>.torrent: a refresh always brings a new article
#   anything else                   404 (e.g. the dead web seed of qbtapi-multi)

import http.server
import os
import re
import sys
import threading
import time
import urllib.parse
from xml.sax.saxutils import escape

host, port = sys.argv[1].rsplit(':', 1)
torrents = sys.argv[2]
lock = threading.Lock()
fetches = {}  # growing feed token -> number of fetches
SAFE_NAME = re.compile(r'^[A-Za-z0-9._-]+$')
BASE_DATE = 1795600000  # Wed, 25 Nov 2026 09:46:40 +0000


def rfc2822(timestamp):
    t = time.gmtime(timestamp)
    return '%s, %02d %s %d %02d:%02d:%02d +0000' % (('Mon', 'Tue', 'Wed', 'Thu', 'Fri', 'Sat', 'Sun')[t.tm_wday], t.tm_mday,
                                                ('Jan', 'Feb', 'Mar', 'Apr', 'May', 'Jun', 'Jul', 'Aug', 'Sep', 'Oct',
                                                 'Nov', 'Dec')[t.tm_mon - 1], t.tm_year, t.tm_hour, t.tm_min, t.tm_sec)


def generated_torrent(name):
    raw = name.encode()
    info = b'd6:lengthi16e4:name%d:%s12:piece lengthi16384e6:pieces20:%se' % (len(raw), raw, b'x' * 20)
    return b'd4:info' + info + b'e'


def item(base, title, guid, date, description, torrent, extra=''):
    return ('<item><title>%s</title><link>%s/%s</link><guid isPermaLink="false">%s</guid><pubDate>%s</pubDate>'
            '<description>%s</description><enclosure url="%s/generated/%s.torrent" type="application/x-bittorrent" '
            'length="16"/>%s</item>') % (escape(title), base, escape(guid), escape(guid),
                                          rfc2822(date), escape(description), base,
                                          escape(torrent), extra)


def feed(base, title, last_build_date, items):
    # the server skips a feed whose lastBuildDate did not change since its last fetch
    return ('<?xml version="1.0" encoding="utf-8"?>\n<rss version="2.0" xmlns:dc="http://purl.org/dc/elements/1.1/">'
            '<channel><title>%s</title><link>%s/</link><description>qbtapi integration test feed</description>'
            '<lastBuildDate>%s</lastBuildDate>%s</channel></rss>\n') % (escape(title), base, last_build_date, ''.join(items))


def static_feed(base):
    return feed(base, 'qbtapi static feed', 'Wed, 25 Nov 2026 10:00:00 +0000', [
        item(base, 'qbtapi static item one', 'qbtapi-static-1', BASE_DATE, 'first item', 'qbtapi-static-1',
             '<dc:creator>qbtapi creator</dc:creator>'),
        item(base, 'qbtapi static item two', 'qbtapi-static-2', BASE_DATE - 86400, 'second item', 'qbtapi-static-2'),
        item(base, 'qbtapi static item three', 'qbtapi-static-3', BASE_DATE - 2 * 86400, 'third item, with an isRead element',
             'qbtapi-static-3', '<isRead>yes</isRead>'),
    ])


def growing_feed(base, token):
    with lock:
        count = fetches[token] = fetches.get(token, 0) + 1
    return feed(base, 'qbtapi growing feed ' + token, rfc2822(BASE_DATE + count * 3600), [
        item(base, 'qbtapi growing %s item %04d' % (token, index), '%s-%d' % (token, index), BASE_DATE + index * 3600,
             'item %d' % index, 'qbtapi-rss-%s-%d' % (token, index)) for index in range(count, 0, -1)])


class Handler(http.server.BaseHTTPRequestHandler):
    def answer(self, status, content_type, body):
        self.send_response(status)
        self.send_header('Content-Type', content_type)
        self.send_header('Content-Length', str(len(body)))
        self.end_headers()
        self.wfile.write(body)

    def do_GET(self):
        base = 'http://' + (self.headers.get('Host') or '%s:%s' % (host, port))
        path = urllib.parse.unquote(urllib.parse.urlsplit(self.path).path)
        parts = path.strip('/').split('/')
        name = parts[-1]
        if len(parts) == 2 and parts[0] == 'torrents' and SAFE_NAME.match(name) and name.endswith('.torrent'):
            try:
                with open(os.path.join(torrents, name), 'rb') as torrent:
                    return self.answer(200, 'application/x-bittorrent', torrent.read())
            except OSError:
                pass
        elif len(parts) == 2 and parts[0] == 'generated' and SAFE_NAME.match(name) and name.endswith('.torrent'):
            return self.answer(200, 'application/x-bittorrent', generated_torrent(name[:-len('.torrent')]))
        elif path == '/feeds/static.xml':
            return self.answer(200, 'application/rss+xml; charset=utf-8', static_feed(base).encode())
        elif len(parts) == 3 and parts[:2] == ['feeds', 'growing'] and SAFE_NAME.match(name) and name.endswith('.xml'):
            return self.answer(200, 'application/rss+xml; charset=utf-8', growing_feed(base, name[:-len('.xml')]).encode())
        self.answer(404, 'text/plain', b'not found')

    def log_message(self, *args):
        pass


http.server.ThreadingHTTPServer((host, int(port)), Handler).serve_forever()
