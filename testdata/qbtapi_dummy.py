#VERSION: 1.00
#AUTHORS: go-qbittorrent-webapi
# Offline search plugin for the integration tests (scripts/test-matrix.sh): it makes no network call and
# always reports the same three results.

from novaprinter import prettyPrinter


class qbtapi_dummy(object):
    url = 'http://example.invalid'
    name = 'qbtapi dummy'
    supported_categories = {'all': '0', 'movies': '6'}

    def search(self, what, cat='all'):
        for i in range(3):
            prettyPrinter({'link': 'magnet:?xt=urn:btih:%040d' % i, 'name': 'Result %d %s' % (i, what),
                           'size': '1048576', 'seeds': 5, 'leech': 1, 'engine_url': self.url,
                           'desc_link': 'http://example.invalid/%d' % i, 'pub_date': 1700000000})
