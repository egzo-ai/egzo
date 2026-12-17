#!/usr/bin/env python3
# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (C) Neopeak Internet Solutions inc.

"""A TLS front for the specs' plain-HTTP test registry, for a guest Docker daemon that can only reach port 443 through the proxy.

It listens on 443 with the given certificate and key and forwards each accepted connection to the plain-HTTP registry on
HOST:PORT, byte for byte, so Docker inside a Kata guest pulls from the local test registry through egzo's proxy without
ever reaching Docker Hub.

Usage: registry_tls.py CERT KEY HOST PORT"""

import socket
import socketserver
import ssl
import sys
import threading

CERT, KEY, HOST, PORT = sys.argv[1], sys.argv[2], sys.argv[3], int(sys.argv[4])


def copy(source, destination):
    try:
        while data := source.recv(1 << 16):
            destination.sendall(data)
    except OSError:
        pass
    finally:
        try:
            destination.shutdown(socket.SHUT_WR)
        except OSError:
            pass


class Handler(socketserver.BaseRequestHandler):
    def handle(self):
        client = self.request
        try:
            client.do_handshake()
        except OSError:
            return
        try:
            upstream = socket.create_connection((HOST, PORT), timeout=15)
        except OSError:
            client.close()
            return
        forward = threading.Thread(target=copy, args=(client, upstream), daemon=True)
        forward.start()
        copy(upstream, client)
        forward.join(timeout=30)
        for sock in (client, upstream):
            try:
                sock.close()
            except OSError:
                pass


class Server(socketserver.ThreadingTCPServer):
    allow_reuse_address = True
    daemon_threads = True


server = Server(("0.0.0.0", 443), Handler)
context = ssl.create_default_context(ssl.Purpose.CLIENT_AUTH)
context.minimum_version = ssl.TLSVersion.TLSv1_2
context.load_cert_chain(CERT, KEY)
# The handshake is each connection's, in its handler thread, so a client that stalls in it holds up no other.
server.socket = context.wrap_socket(server.socket, server_side=True, do_handshake_on_connect=False)
server.serve_forever()
