# TCP relay of scripts/test-matrix.sh --no-internet: the qBittorrent containers then run on an internal Docker
# network (no route to the internet, and no published port), and this relay, in a container attached to both
# that network and the default bridge, forwards each published WebUI port to its server, byte for byte (the
# server still sees the Host header the tests send).
# Usage: python3 tcp_relay.py <listen port>:<target host>:<target port>...

import socket
import sys
import threading


def pipe(source, destination):
    try:
        while True:
            data = source.recv(65536)
            if not data:
                break
            destination.sendall(data)
    except OSError:
        pass
    finally:
        for connection in (source, destination):
            try:
                connection.shutdown(socket.SHUT_RDWR)
            except OSError:
                pass


def serve(listen_port, target_host, target_port):
    server = socket.create_server(('0.0.0.0', listen_port))
    while True:
        client, _ = server.accept()
        try:
            upstream = socket.create_connection((target_host, target_port), 10)
        except OSError:
            client.close()
            continue
        threading.Thread(target=pipe, args=(client, upstream), daemon=True).start()
        threading.Thread(target=pipe, args=(upstream, client), daemon=True).start()


threads = []
for spec in sys.argv[1:]:
    listen, host, port = spec.split(':')
    thread = threading.Thread(target=serve, args=(int(listen), host, int(port)), daemon=True)
    thread.start()
    threads.append(thread)
for thread in threads:
    thread.join()
