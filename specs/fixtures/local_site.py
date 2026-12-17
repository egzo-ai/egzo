#!/usr/bin/env python3
# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (C) Neopeak Internet Solutions inc.

"""A local HTTPS stand-in for the public sites the specs used to reach (see sitekit.py).

It answers under every name sitekit.HOSTS lists (the egress network gives this container those network aliases), with a certificate
of the test CA the project trusts upstream (`proxy.upstream`). What it serves does not depend on the name it is reached by:

    GET  /forms/post   an HTML form with custname and custtel, posting to /post
    GET  /redirect     302 to https://example.org/landing, another host
    GET  /landing      the page a redirect lands on, titled "Landed"
    *    /headers, /get, /post, /anything[/...]
                       httpbin's echo: {"args", "headers", "method", "url"} and, for a body, {"data", "form", "json", "files"}
    GET  anything else "Example Domain"

Every request is a JSON line in LOG: method, host, path, headers and the form it carried.

Usage: local_site.py CERT KEY LOG"""

import json
import ssl
import sys
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from urllib.parse import parse_qs, urlsplit

CERT, KEY, LOG = sys.argv[1], sys.argv[2], sys.argv[3]
REDIRECT_TO = "https://example.org/landing"

EXAMPLE = """<!doctype html>
<html><head><title>Example Domain</title></head>
<body><h1>Example Domain</h1><p>This domain is for use in illustrative examples.</p></body></html>
"""

LANDING = """<!doctype html>
<html><head><title>Landed</title></head>
<body><h1>Landed</h1><p>The page a redirect leads to.</p></body></html>
"""

FORM = """<!doctype html>
<html><head><title>Form</title></head>
<body><form method="post" action="/post">
<label>Name <input name="custname" type="text"></label>
<label>Telephone <input name="custtel" type="tel"></label>
<button type="submit">Submit</button>
</form></body></html>
"""


def single(values):
    """httpbin gives a name sent once as a string, and a name sent more than once as a list."""
    return {key: found[0] if len(found) == 1 else found for key, found in values.items()}


def echoes(path):
    return path in ("/headers", "/get", "/post", "/anything") or path.startswith("/anything/")


class Handler(BaseHTTPRequestHandler):
    protocol_version = "HTTP/1.1"

    def log_message(self, *args):
        pass

    def send(self, status, body, content_type, extra=()):
        self.send_response(status)
        self.send_header("Content-Type", content_type)
        self.send_header("Content-Length", str(len(body)))
        for name, value in extra:
            self.send_header(name, value)
        self.end_headers()
        if self.command != "HEAD":
            self.wfile.write(body)

    def send_text(self, status, text, content_type="text/html; charset=utf-8", extra=()):
        self.send(status, text.encode(), content_type, extra)

    def record(self, form=None):
        with open(LOG, "a") as log:
            log.write(json.dumps({"method": self.command, "host": self.headers.get("Host"), "path": self.path,
                                  "headers": dict(self.headers), "form": form}) + "\n")

    def echo(self, raw):
        """What httpbin answers: the request as it arrived, the header names in its capitalization (X-Site-Key)."""
        parts = urlsplit(self.path)
        headers = {"-".join(word.capitalize() for word in name.split("-")): value for name, value in self.headers.items()}
        answer = {"args": single(parse_qs(parts.query, keep_blank_values=True)), "headers": headers, "method": self.command,
                  "url": f"https://{self.headers.get('Host')}{self.path}"}
        if parts.path == "/headers":
            answer = {"headers": headers}
        elif self.command != "GET" or raw:
            text = raw.decode(errors="replace")
            form = {}
            if (self.headers.get("Content-Type") or "").startswith("application/x-www-form-urlencoded"):
                form = single(parse_qs(text, keep_blank_values=True))
            try:
                body = json.loads(text) if text else None
            except ValueError:
                body = None
            answer |= {"data": text, "files": {}, "form": form, "json": body}
        self.record(answer.get("form"))
        self.send_text(200, json.dumps(answer), "application/json")

    def do_GET(self):
        path = urlsplit(self.path).path
        if echoes(path):
            return self.echo(b"")
        self.record()
        if path == "/forms/post":
            return self.send_text(200, FORM)
        if path == "/redirect":
            return self.send_text(302, "", extra=[("Location", REDIRECT_TO)])
        if path == "/landing":
            return self.send_text(200, LANDING)
        return self.send_text(200, EXAMPLE)

    do_HEAD = do_GET

    def do_POST(self):
        raw = self.rfile.read(int(self.headers.get("Content-Length") or 0))
        if echoes(urlsplit(self.path).path):
            return self.echo(raw)
        self.record()
        return self.send_text(404, "<html><title>Not Found</title></html>")

    do_PUT = do_PATCH = do_DELETE = do_POST


server = ThreadingHTTPServer(("0.0.0.0", 443), Handler)
context = ssl.create_default_context(ssl.Purpose.CLIENT_AUTH)
context.minimum_version = ssl.TLSVersion.TLSv1_2
context.load_cert_chain(CERT, KEY)
server.socket = context.wrap_socket(server.socket, server_side=True)
open(LOG, "a").close()
server.serve_forever()
