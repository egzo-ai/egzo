#!/usr/bin/env python3
# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (C) Neopeak Internet Solutions inc.

"""A local HTTPS stand-in for the public sites the browser specs use.

It answers as both example.com and httpbin.org (the egress network gives this container those network
aliases), with a certificate of the test CA the project trusts upstream (`proxy.upstream`):

    GET  /            "Example Domain", the page the browser specs open
    GET  /forms/post  an HTML form with custname and custtel, posting to /post
    POST /post        httpbin's answer: {"form": {...}, "headers": {...}, ...}

Usage: local_site.py CERT KEY LOG"""

import json
import ssl
import sys
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from urllib.parse import parse_qs

CERT, KEY, LOG = sys.argv[1], sys.argv[2], sys.argv[3]

EXAMPLE = """<!doctype html>
<html><head><title>Example Domain</title></head>
<body><h1>Example Domain</h1><p>This domain is for use in illustrative examples.</p></body></html>
"""

FORM = """<!doctype html>
<html><head><title>Form</title></head>
<body><form method="post" action="/post">
<label>Name <input name="custname" type="text"></label>
<label>Telephone <input name="custtel" type="tel"></label>
<button type="submit">Submit</button>
</form></body></html>
"""


class Handler(BaseHTTPRequestHandler):
    protocol_version = "HTTP/1.1"

    def log_message(self, *args):
        pass

    def send_text(self, status, text, content_type="text/html; charset=utf-8"):
        body = text.encode()
        self.send_response(status)
        self.send_header("Content-Type", content_type)
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)

    def record(self, body=None):
        with open(LOG, "a") as log:
            log.write(json.dumps({"method": self.command, "host": self.headers.get("Host"), "path": self.path,
                                  "headers": dict(self.headers), "form": body}) + "\n")

    def do_GET(self):
        self.record()
        if self.path == "/":
            return self.send_text(200, EXAMPLE)
        if self.path == "/forms/post":
            return self.send_text(200, FORM)
        return self.send_text(404, "<html><title>Not Found</title></html>")

    def do_POST(self):
        length = int(self.headers.get("Content-Length") or 0)
        raw = self.rfile.read(length).decode()
        form = {key: values[0] for key, values in parse_qs(raw, keep_blank_values=True).items()}
        self.record(form)
        if self.path == "/post":
            answer = {
                "args": {},
                "data": raw,
                "files": {},
                "form": form,
                "headers": {key: value for key, value in self.headers.items()},
                "json": None,
                "url": f"https://{self.headers.get('Host')}/post",
            }
            return self.send_text(200, json.dumps(answer), "application/json")
        return self.send_text(404, "<html><title>Not Found</title></html>")


server = ThreadingHTTPServer(("0.0.0.0", 443), Handler)
context = ssl.create_default_context(ssl.Purpose.CLIENT_AUTH)
context.minimum_version = ssl.TLSVersion.TLSv1_2
context.load_cert_chain(CERT, KEY)
server.socket = context.wrap_socket(server.socket, server_side=True)
open(LOG, "a").close()
server.serve_forever()
