# SMTP sink for the integration tests (scripts/test-matrix.sh runs it inside the qBittorrent container): it
# accepts every message without delivering it and drops it in a spool directory as <first recipient>.eml,
# so that the test can see through the WebAPI (app/getDirectoryContent) that the server sent it.
# Usage: python3 smtp_sink.py <host:port> <spool directory>

import os
import re
import socketserver
import sys

host, port = sys.argv[1].rsplit(':', 1)
spool = sys.argv[2]
os.makedirs(spool, exist_ok=True)


class Handler(socketserver.StreamRequestHandler):
    def reply(self, line):
        self.wfile.write((line + '\r\n').encode())

    def handle(self):
        self.reply('220 qbtapi smtp sink')
        recipients = []
        while True:
            line = self.rfile.readline()
            if not line:
                return
            command = line.decode('utf-8', 'replace').strip()
            verb = command[:4].upper()
            if verb == 'MAIL':
                recipients = []
                self.reply('250 OK')
            elif verb == 'RCPT':
                recipients.append(command.split(':', 1)[1].strip().strip('<>'))
                self.reply('250 OK')
            elif verb == 'DATA':
                self.reply('354 End data with <CR><LF>.<CR><LF>')
                message = []
                while True:
                    data = self.rfile.readline()
                    if not data or data.rstrip(b'\r\n') == b'.':
                        break
                    message.append(data)
                name = re.sub(r'[^A-Za-z0-9@._-]', '_', recipients[0] if recipients else 'unknown')
                partial = os.path.join(spool, '.' + name)
                with open(partial, 'wb') as output:
                    output.write(b''.join(message))
                os.rename(partial, os.path.join(spool, name + '.eml'))
                self.reply('250 OK')
            elif verb == 'QUIT':
                self.reply('221 Bye')
                return
            else:  # EHLO / HELO / RSET / NOOP: no extension (no STARTTLS, no AUTH)
                self.reply('250 OK')


socketserver.ThreadingTCPServer.allow_reuse_address = True
socketserver.ThreadingTCPServer((host, int(port)), Handler).serve_forever()
