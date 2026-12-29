# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (C) Neopeak Internet Solutions inc.

"""Local Vaultwarden fixture for the real-backend integration suite.

Starts a pinned Vaultwarden container behind a temporary Python TLS reverse proxy, creates a throwaway account
through the Vaultwarden API (with openssl for the Bitwarden crypto primitives), logs in with the real bw CLI, seeds
fixtures through `bw create item`, and cleans everything up. Never prints a value.
"""

import base64
import hashlib
import hmac
import http.client
import json
import os
import secrets
import shutil
import socket
import ssl
import subprocess
import tempfile
import threading
import time
import urllib.request
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path

VW_IMAGE = "docker.io/vaultwarden/server:1.38.0@sha256:56a42f2a8c00a9cdc4ba9e4bcbbe752799d2fa602544b380aa487ca1013ff950"
VW_EMAIL = "vault-test@egzo.invalid"
VW_PASSWORD = "vault-integration-master-password"
FIXTURE_USER = "fixture-user-12"
FIXTURE_PASSWORD = "fixture-password-1234"
FIXTURE_CUSTOM = "fixture-custom-12345"
FIXTURE_NOTE_LINES = ("note-one-12345", "note-two-6789")
FIXTURE_NOTES = "\n".join(FIXTURE_NOTE_LINES)
FIXTURE_TOTP = "JBSWY3DPEHPK3PXP"
FIXTURE_URI = "https://example.com"
FIXTURE_SSH_PRIVATE = "-----BEGIN OPENSSH PRIVATE KEY-----\nfixture-private-key-body\n-----END OPENSSH PRIVATE KEY-----\n"
FIXTURE_SSH_PUBLIC = "ssh-ed25519 AAAAfixture"
FIXTURE_SSH_FINGERPRINT = "SHA256:fixture-fp"
FIXTURE_REPROMPT_PASSWORD = "reprompt-password-must-not-leak"
FIXTURE_TRASHED_PASSWORD = "trashed-password-must-not-leak"

AMBIENT_PROXIES = ("HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY", "http_proxy", "https_proxy", "all_proxy")


def _free_port():
    with socket.socket(socket.AF_INET, socket.SOCK_STREAM) as sock:
        sock.bind(("127.0.0.1", 0))
        return sock.getsockname()[1]


def _clean_env(extra=None):
    env = {key: value for key, value in os.environ.items() if key not in (*AMBIENT_PROXIES, "BW_SESSION")}
    env.update(extra or {})
    return env


def _run(args, env=None, input=None):
    completed = subprocess.run(args, env=env, input=input, capture_output=True)
    if completed.returncode != 0:
        stderr = completed.stderr.decode(errors="replace").strip()
        raise RuntimeError(f"{os.path.basename(args[0])} failed: {stderr}")
    return completed.stdout


def _base64(data):
    return base64.b64encode(data).decode()


def _hkdf_expand(prk, info, length):
    out, previous = b"", b""
    counter = 1
    while len(out) < length:
        previous = hmac.new(prk, previous + info + bytes([counter]), hashlib.sha256).digest()
        out += previous
        counter += 1
    return out[:length]


class VaultwardenServer:
    def __init__(self):
        for tool in ("bw", "docker", "openssl"):
            if not shutil.which(tool):
                raise RuntimeError(f"EGZO_VAULT_VAULTWARDEN=1 requires {tool} on PATH")
        info = subprocess.run(["docker", "info"], capture_output=True)
        if info.returncode != 0:
            raise RuntimeError("EGZO_VAULT_VAULTWARDEN=1 requires a usable Docker daemon")
        version = subprocess.run(["bw", "--version"], capture_output=True, text=True)
        if version.returncode != 0 or not version.stdout.strip():
            raise RuntimeError("EGZO_VAULT_VAULTWARDEN=1 could not run bw --version")

    @property
    def env(self):
        return dict(self.egzo_env)

    @property
    def login_id(self):
        return self.login_id_

    @property
    def trash_id(self):
        return self.trash_id_

    def __enter__(self):
        self.work = Path(tempfile.mkdtemp(prefix="egzo-vaultwarden-"))
        self.container = None
        self.http_server = None
        try:
            self._start()
            return self
        except Exception:
            self.close()
            raise

    def __exit__(self, *exc):
        self.close()

    def close(self):
        if getattr(self, "container", None):
            subprocess.run(["docker", "rm", "-f", self.container], capture_output=True)
            self.container = None
        if getattr(self, "http_server", None):
            try:
                self.http_server.shutdown()
                self.http_server.server_close()
            finally:
                self.http_server = None
        if getattr(self, "work", None):
            shutil.rmtree(self.work, ignore_errors=True)

    def _start(self):
        cert_dir = self.work / "certs"
        cert_dir.mkdir()
        cert, key = cert_dir / "cert.pem", cert_dir / "key.pem"
        _run(
            [
                "openssl", "req", "-x509", "-newkey", "rsa:2048", "-nodes",
                "-keyout", str(key), "-out", str(cert), "-days", "2",
                "-subj", "/CN=127.0.0.1", "-addext", "subjectAltName=IP:127.0.0.1",
            ]
        )

        vw_port = _free_port()
        handler = self._proxy_handler(vw_port)
        self.http_server = ThreadingHTTPServer(("127.0.0.1", 0), handler)
        tls_port = self.http_server.server_address[1]
        context = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
        context.minimum_version = ssl.TLSVersion.TLSv1_2
        context.load_cert_chain(certfile=str(cert), keyfile=str(key))
        self.http_server.socket = context.wrap_socket(self.http_server.socket, server_side=True)
        threading.Thread(target=self.http_server.serve_forever, daemon=True).start()

        data_dir = self.work / "data"
        data_dir.mkdir()
        self.container = f"egzo-vw-{os.getpid()}-{secrets.token_hex(4)}"
        self.base_url = f"https://127.0.0.1:{tls_port}"
        args = [
            "docker", "run", "-d", "--rm", "--name", self.container,
            "-p", f"127.0.0.1:{vw_port}:80", "-v", f"{data_dir}:/data",
            "-e", "SIGNUPS_ALLOWED=true", "-e", f"DOMAIN={self.base_url}", VW_IMAGE,
        ]
        result = subprocess.run(args, capture_output=True, text=True)
        if result.returncode != 0:
            raise RuntimeError(f"could not start Vaultwarden: {result.stderr.strip() or result.stdout.strip()}")
        self._wait_alive()
        self._register_account()
        self._seed()

    def _proxy_handler(self, vw_port):
        class Handler(BaseHTTPRequestHandler):
            def _forward(self):
                length = int(self.headers.get("Content-Length", "0") or "0")
                body = self.rfile.read(length) if length else None
                request_headers = {
                    name: value
                    for name, value in self.headers.items()
                    if name.lower() != "accept-encoding"
                }
                connection = http.client.HTTPConnection("127.0.0.1", vw_port, timeout=30)
                connection.request(self.command, self.path, body=body, headers=request_headers)
                response = connection.getresponse()
                data = response.read()
                self.send_response(response.status)
                # Forward only a fixed content type instead of arbitrary upstream headers.
                content_type = response.getheader("Content-Type", "")
                if content_type.startswith("application/json"):
                    self.send_header("Content-Type", "application/json")
                elif content_type.startswith("text/html"):
                    self.send_header("Content-Type", "text/html; charset=utf-8")
                elif content_type.startswith("text/plain"):
                    self.send_header("Content-Type", "text/plain; charset=utf-8")
                self.send_header("Content-Length", str(len(data)))
                self.end_headers()
                if self.command != "HEAD":
                    self.wfile.write(data)
                connection.close()

            do_GET = do_POST = do_PUT = do_PATCH = do_DELETE = do_HEAD = _forward

            def log_message(self, *args):
                pass

        return Handler

    def _opener(self):
        return urllib.request.build_opener(
            urllib.request.ProxyHandler({}),
            urllib.request.HTTPSHandler(context=ssl._create_unverified_context()),
        )

    def _wait_alive(self):
        deadline = time.time() + 60
        while time.time() < deadline:
            try:
                with self._opener().open(self.base_url + "/alive", timeout=5) as response:
                    if response.status == 200:
                        return
            except Exception:
                pass
            time.sleep(0.2)
        logs = subprocess.run(["docker", "logs", self.container], capture_output=True, text=True)
        raise RuntimeError(f"local Vaultwarden did not start at {self.base_url}: {logs.stderr.strip()}")

    def _post(self, path, body):
        request = urllib.request.Request(
            self.base_url + path,
            data=json.dumps(body).encode(),
            headers={"Content-Type": "application/json", "Accept": "application/json"},
            method="POST",
        )
        try:
            with self._opener().open(request, timeout=30) as response:
                data = response.read()
                return json.loads(data) if data else None
        except urllib.error.HTTPError as error:
            body = error.read().decode(errors="replace").strip()
            raise RuntimeError(f"Vaultwarden registration failed ({error.code}): {body}") from None

    def _register_account(self):
        token = self._post("/identity/accounts/register/send-verification-email", {"email": VW_EMAIL, "name": "Test"})
        crypto = self.work / "crypto"
        crypto.mkdir()
        rsa_key, rsa_der, pub_der = crypto / "key.pem", crypto / "key.der", crypto / "pub.der"
        _run(["openssl", "genpkey", "-algorithm", "RSA", "-pkeyopt", "rsa_keygen_bits:2048", "-out", str(rsa_key)])
        _run(["openssl", "pkcs8", "-topk8", "-nocrypt", "-in", str(rsa_key), "-outform", "DER", "-out", str(rsa_der)])
        _run(["openssl", "pkey", "-in", str(rsa_key), "-pubout", "-outform", "DER", "-out", str(pub_der)])

        master_key = hashlib.pbkdf2_hmac("sha256", VW_PASSWORD.encode(), VW_EMAIL.lower().encode(), 600000, 32)
        auth_hash = _base64(hashlib.pbkdf2_hmac("sha256", master_key, VW_PASSWORD.encode(), 1, 32))
        stretched = _hkdf_expand(master_key, b"enc", 32) + _hkdf_expand(master_key, b"mac", 32)
        user_key = os.urandom(64)

        def encrypt_enc_string(key, plaintext):
            iv = os.urandom(16)
            encrypted = _run(
                ["openssl", "enc", "-aes-256-cbc", "-K", key[:32].hex(), "-iv", iv.hex(), "-nosalt"],
                input=plaintext,
            )
            mac = hmac.new(key[32:], iv + encrypted, hashlib.sha256).digest()
            return "2." + _base64(iv) + "|" + _base64(encrypted) + "|" + _base64(mac)

        body = {
            "email": VW_EMAIL,
            "emailVerificationToken": token,
            "masterPasswordHash": auth_hash,
            "masterPasswordHint": None,
            "userSymmetricKey": encrypt_enc_string(stretched, user_key),
            "userAsymmetricKeys": {
                "publicKey": _base64(pub_der.read_bytes()),
                "encryptedPrivateKey": encrypt_enc_string(user_key, rsa_der.read_bytes()),
            },
            "kdf": 0,
            "kdfIterations": 600000,
        }
        self._post("/identity/accounts/register/finish", body)

    def _bw_env(self):
        appdata = self.work / "bw-appdata"
        home = self.work / "bw-home"
        appdata.mkdir(exist_ok=True)
        home.mkdir(exist_ok=True)
        return _clean_env(
            {
                "BITWARDENCLI_APPDATA_DIR": str(appdata),
                "HOME": str(home),
                "NODE_TLS_REJECT_UNAUTHORIZED": "0",
            }
        )

    def _bw(self, env, *args):
        output = _run(["bw", "--nointeraction", *args], env=env)
        return output.decode()

    def _seed(self):
        env = self._bw_env()
        self._bw(env, "config", "server", self.base_url)
        env["EGZO_VW_TEST_PASSWORD"] = VW_PASSWORD
        session = self._bw(env, "login", VW_EMAIL, "--passwordenv", "EGZO_VW_TEST_PASSWORD", "--raw").strip()
        env.pop("EGZO_VW_TEST_PASSWORD", None)
        env["BW_SESSION"] = session
        self._bw(env, "sync")

        login = {
            "type": 1, "favorite": False, "reprompt": 0, "name": "egzo-vault-fixture",
            "notes": FIXTURE_NOTES,
            "login": {
                "username": FIXTURE_USER,
                "password": FIXTURE_PASSWORD,
                "totp": FIXTURE_TOTP,
                "uris": [{"match": None, "uri": FIXTURE_URI}],
            },
            "fields": [
                {"name": "custom_text", "value": FIXTURE_CUSTOM, "type": 0},
                {"name": "empty_field", "value": "", "type": 1},
                {"name": "linked_user", "value": "", "type": 3, "linkedId": 100},
                {"name": "linked_pass", "value": "", "type": 3, "linkedId": 101},
                {"name": "dup", "value": "one", "type": 0},
                {"name": "dup", "value": "two", "type": 0},
            ],
        }
        self.login_id_ = self._create_item(env, login)
        self._create_item(env, {
            "type": 1, "favorite": False, "reprompt": 1, "name": "egzo-vault-reprompt",
            "notes": "", "login": {"username": "u", "password": FIXTURE_REPROMPT_PASSWORD}, "fields": [],
        })
        self._create_item(env, {
            "type": 5, "favorite": False, "reprompt": 0, "name": "egzo-vault-ssh",
            "notes": "",
            "sshKey": {
                "privateKey": FIXTURE_SSH_PRIVATE,
                "publicKey": FIXTURE_SSH_PUBLIC,
                "keyFingerprint": FIXTURE_SSH_FINGERPRINT,
            },
            "fields": [],
        })
        self.trash_id_ = self._create_item(env, {
            "type": 1, "favorite": False, "reprompt": 0, "name": "egzo-vault-trash",
            "notes": "", "login": {"username": "u", "password": FIXTURE_TRASHED_PASSWORD}, "fields": [],
        })
        self._bw(env, "delete", "item", self.trash_id_)
        self._bw(env, "sync")
        self.egzo_env = {
            "BITWARDENCLI_APPDATA_DIR": env["BITWARDENCLI_APPDATA_DIR"],
            "HOME": env["HOME"],
            "BW_SESSION": env["BW_SESSION"],
            "NODE_TLS_REJECT_UNAUTHORIZED": "0",
        }

    def _create_item(self, env, item):
        encoded = base64.b64encode(json.dumps(item).encode()).decode()
        created = json.loads(self._bw(env, "create", "item", encoded))
        return created["id"]
