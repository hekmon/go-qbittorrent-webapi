# Deterministic fixtures of the integration tests: the content of the test torrents (fixed bytes, SHA-256 in
# counter mode over the file path: fixtureContent in the Go tests computes the same) and their .torrent files,
# which are the ones committed in testdata/torrents/ (the Go tests read those). scripts/test-matrix.sh runs it
# inside each qBittorrent container, for the HTTP fixture server and the seeding qBittorrent instance.
#
# Usage: python3 fixtures.py <output directory> [<committed torrents directory>]
#   writes <output>/torrents/<name>.torrent and the content the seeder seeds in <output>/seed/ (the last file of
#   qbtapi-partial left out: the seeder never completes it, so a downloading peer stays connected to it), then
#   checks that the .torrent files are byte for byte the ones of the committed directory, when given.
#   Regenerate the committed files with: python3 testdata/fixtures.py <scratch dir> and copy <scratch>/torrents/.
#        python3 fixtures.py --wait-seeder <seeder WebUI URL> <timeout seconds>
#   waits until the seeding instance has checked its torrents (no authentication: localhost).

import hashlib
import json
import os
import sys
import time
import urllib.request

TRACKER = 'http://127.0.0.1:6970/announce'  # testdata/tracker.py, inside the container
DEAD_TRACKER = 'http://127.0.0.1:1/announce'  # a closed port: the announces fail at once
DEAD_WEB_SEED = 'http://127.0.0.1:6980/webseed/'  # testdata/fixture_server.py answers 404
PIECE_LENGTH = 16384
CREATION_DATE = 1767225600  # 2026-01-01T00:00:00Z
CREATED_BY = 'qbtapi fixtures'

# name, files (path in the torrent, size), trackers by tier, web seeds, seeded by the seeder: 'complete',
# 'partial' (without its last file) or None (no data anywhere)
FIXTURES = [
    ('qbtapi-multi', [('a.txt', 1500), ('b.txt', 2500), ('sub/c.bin', 20000), ('sub/d.bin', 30000)],
     [[TRACKER], [DEAD_TRACKER]], [DEAD_WEB_SEED], None),
    ('qbtapi-seeded', [('01.txt', 1100), ('02.txt', 1300), ('data/03.bin', 70000), ('data/04.bin', 90000),
                       ('05.bin', 30000)],
     [[TRACKER]], [], 'complete'),
    ('qbtapi-partial', [('x.bin', 60000), ('y.bin', 60000), ('z.bin', 40000)], [[TRACKER]], [], 'partial'),
    ('qbtapi-single.bin', None, [[TRACKER]], [], 'complete'),
]
SINGLE_FILE_SIZE = 50000


def bencode(value):
    if isinstance(value, int):
        return b'i%de' % value
    if isinstance(value, str):
        value = value.encode()
    if isinstance(value, bytes):
        return b'%d:%s' % (len(value), value)
    if isinstance(value, list):
        return b'l' + b''.join(bencode(item) for item in value) + b'e'
    if isinstance(value, dict):
        items = sorted((key.encode() if isinstance(key, str) else key, item) for key, item in value.items())
        return b'd' + b''.join(bencode(key) + bencode(item) for key, item in items) + b'e'
    raise TypeError(value)


def content(path, size):
    """The bytes of a fixture file: SHA-256 of "qbtapi fixture <path>" + an 8 bytes big endian counter."""
    seed = ('qbtapi fixture ' + path).encode()
    blocks = (hashlib.sha256(seed + counter.to_bytes(8, 'big')).digest() for counter in range((size + 31) // 32))
    return b''.join(blocks)[:size]


def files_of(name, files):
    """The (path on disk, size) of each file, the path relative to the save path."""
    if files is None:
        return [(name, SINGLE_FILE_SIZE)]
    return [(name + '/' + path, size) for path, size in files]


def torrent(name, files, trackers, web_seeds):
    data = b''.join(content(path, size) for path, size in files_of(name, files))
    pieces = b''.join(hashlib.sha1(data[start:start + PIECE_LENGTH]).digest()
                      for start in range(0, len(data), PIECE_LENGTH))
    info = {'name': name, 'piece length': PIECE_LENGTH, 'pieces': pieces}
    if files is None:
        info['length'] = SINGLE_FILE_SIZE
    else:
        info['files'] = [{'length': size, 'path': path.split('/')} for path, size in files]
    metainfo = {'announce': trackers[0][0], 'comment': 'qbtapi fixture ' + name, 'created by': CREATED_BY,
                'creation date': CREATION_DATE, 'info': info}
    if len(trackers) > 1:
        metainfo['announce-list'] = trackers
    if web_seeds:
        metainfo['url-list'] = web_seeds
    return bencode(metainfo)


def generate(output, committed):
    os.makedirs(os.path.join(output, 'torrents'), exist_ok=True)
    mismatches = []
    for name, files, trackers, web_seeds, seeded in FIXTURES:
        data = torrent(name, files, trackers, web_seeds)
        with open(os.path.join(output, 'torrents', name + '.torrent'), 'wb') as out:
            out.write(data)
        if committed is not None:
            with open(os.path.join(committed, name + '.torrent'), 'rb') as reference:
                if reference.read() != data:
                    mismatches.append(name)
        if seeded is None:
            continue
        on_disk = files_of(name, files)
        if seeded == 'partial':
            on_disk = on_disk[:-1]
        for path, size in on_disk:
            target = os.path.join(output, 'seed', path)
            os.makedirs(os.path.dirname(target), exist_ok=True)
            with open(target, 'wb') as out:
                out.write(content(path, size))
    if mismatches:
        sys.exit('generated .torrent files differ from the committed ones: %s' % ', '.join(mismatches))


def wait_seeder(url, timeout):
    """Waits until the seeder lists every seeded fixture, checked: complete, or partial for qbtapi-partial."""
    expected = {name: seeded for name, _, _, _, seeded in FIXTURES if seeded}
    deadline = time.time() + timeout
    torrents = []
    while time.time() < deadline:
        try:
            with urllib.request.urlopen(url + '/api/v2/torrents/info', timeout=5) as response:
                torrents = json.load(response)
        except (OSError, ValueError):
            torrents = []
        ready = {}
        for listed in torrents:
            complete = listed['progress'] == 1
            if listed['state'].startswith('checking') or listed['state'] in ('metaDL', 'moving', 'error'):
                continue
            ready[listed['name']] = 'complete' if complete else ('partial' if listed['progress'] > 0 else None)
        if all(ready.get(name) == seeded for name, seeded in expected.items()):
            return
        time.sleep(0.5)
    sys.exit('the seeder is not ready after %ds: %s' % (timeout, [(t['name'], t['state'], t['progress']) for t in torrents]))


if __name__ == '__main__':
    if len(sys.argv) == 4 and sys.argv[1] == '--wait-seeder':
        wait_seeder(sys.argv[2], int(sys.argv[3]))
    elif len(sys.argv) in (2, 3):
        generate(sys.argv[1], sys.argv[2] if len(sys.argv) == 3 else None)
    else:
        sys.exit('usage: fixtures.py <output directory> [<committed torrents directory>]\n'
                 '       fixtures.py --wait-seeder <seeder WebUI URL> <timeout seconds>')
