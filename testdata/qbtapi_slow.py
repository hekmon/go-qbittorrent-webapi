#VERSION: 1.00
#AUTHORS: go-qbittorrent-webapi
# Offline search plugin for the integration tests (scripts/test-matrix.sh): its search runs for a minute before
# reporting a result, so that a test can stop a running search job. It makes no network call.

import time

from novaprinter import prettyPrinter


class qbtapi_slow(object):
    url = 'http://slow.example.invalid'
    name = 'qbtapi slow'
    supported_categories = {'all': '0'}

    def search(self, what, cat='all'):
        time.sleep(60)
        prettyPrinter({'link': 'magnet:?xt=urn:btih:%040d' % 9, 'name': 'Slow result %s' % what,
                       'size': '1048576', 'seeds': 1, 'leech': 1, 'engine_url': self.url,
                       'desc_link': 'http://slow.example.invalid/9', 'pub_date': 1700000000})
