"""Browser tests of the hub as a PWA (#426): the installable manifest and icons, the safe service worker, Web Push opt-in and
delivery for a pending job approval, and removal of the subscription at sign-out."""

import json
import time

import requests
from playwright.sync_api import expect

from conftest import sign_in


def wait_until(check, what, timeout=8.0):
    deadline = time.time() + timeout
    last = None
    while time.time() < deadline:
        last = check()
        if last:
            return last
        time.sleep(0.05)
    raise AssertionError(f"timed out waiting for {what}: {last!r}")


def test_the_manifest_is_served_and_valid_without_a_session(hub):
    base = hub.url
    page = requests.get(base + "/", timeout=10)
    assert page.status_code == 200
    html = page.text
    assert 'rel="manifest"' in html and 'href="/manifest.webmanifest"' in html
    assert 'name="theme-color"' in html and "#000000" in html
    assert "apple-mobile-web-app-capable" in html

    response = requests.get(base + "/manifest.webmanifest", timeout=10)
    assert response.status_code == 200
    assert response.headers["Content-Type"].startswith("application/manifest+json")
    manifest = response.json()
    assert manifest["name"] == "egzo hub"
    assert manifest["short_name"] == "egzo"
    assert manifest["display"] == "standalone"
    assert manifest["start_url"] == "/"
    assert manifest["scope"] == "/"
    assert manifest["theme_color"] == "#000000"
    assert manifest["background_color"] == "#000000"
    icons = {(i["sizes"], i.get("purpose", "any")): i for i in manifest["icons"]}
    for key in [("192x192", "any"), ("512x512", "any"), ("512x512", "maskable")]:
        assert key in icons, f"manifest lacks {key}: {manifest['icons']}"
        icon = icons[key]
        assert icon["type"] == "image/png"
        assert icon["src"].startswith("/")
        image = requests.get(base + icon["src"], timeout=10)
        assert image.status_code == 200
        assert image.headers["Content-Type"] == "image/png"
        assert image.content[:8] == b"\x89PNG\r\n\x1a\n"
        w, h = int.from_bytes(image.content[16:20], "big"), int.from_bytes(image.content[20:24], "big")
        assert f"{w}x{h}" == icon["sizes"]


def test_sign_out_does_not_wait_for_a_service_worker(browser, hub):
    # A browser that blocks service workers (or where registration failed) never settles navigator.serviceWorker.ready.
    # Signing out must still reach the sign-in page, not hang on push cleanup.
    context = browser.new_context(viewport={"width": 1100, "height": 800}, service_workers="block")
    page = context.new_page()
    try:
        sign_in(page, hub, "admin")
        page.get_by_role("button", name="Sign out").click()
        expect(page.get_by_role("button", name="Sign in", exact=True)).to_be_visible(timeout=5000)
    finally:
        context.close()


def test_the_service_worker_registers_caches_only_assets_and_shows_hub_unreachable_offline(single_hub, page):
    sign_in(page, single_hub, "admin")
    # The production build registers /sw.js; wait until it is active, then reload so it controls the page and its assets are cached.
    page.evaluate("() => navigator.serviceWorker.ready.then(r => r.active ? r.active.state : null)")
    page.wait_for_function("async () => { const r = await navigator.serviceWorker.ready; return !!(r.active || r.waiting || r.installing); }")
    page.reload()
    page.wait_for_function("() => navigator.serviceWorker.controller !== null")

    def cached_urls():
        return page.evaluate(
            """async () => {
              const out = [];
              for (const name of await caches.keys()) {
                const cache = await caches.open(name);
                for (const request of await cache.keys()) out.push(request.url);
              }
              return out;
            }"""
        )

    wait_until(cached_urls, "the hashed assets to be cached")
    # An API call while the service worker controls the page is not cached.
    status = page.evaluate("() => fetch('/api/v1/session').then(r => r.status)")
    assert status == 200
    urls = cached_urls()
    assert urls, "the service worker cached no app-shell assets"
    assert all("/assets/" in u for u in urls), f"the service worker cached something other than hashed assets: {urls}"
    assert not any("/api" in u or "/events" in u for u in urls), f"the service worker cached an API response: {urls}"

    # Offline, a navigation shows the hub unreachable page instead of stale data.
    page.context.set_offline(True)
    try:
        page.goto(single_hub.url + "/")
        expect(page.get_by_role("heading", name="Hub unreachable")).to_be_visible()
    finally:
        page.context.set_offline(False)


def push_stub_script(subscription, existing_key=None):
    endpoint = json.dumps(subscription["endpoint"])
    p256dh = json.dumps(subscription["keys"]["p256dh"])
    auth = json.dumps(subscription["keys"]["auth"])
    preset = ""
    if existing_key is not None:
        preset = (
            'try { localStorage.setItem("egzo.e2e.push", "1"); localStorage.setItem("egzo.e2e.pushkey", '
            + json.dumps(existing_key)
            + "); } catch {}"
        )
    return f"""
    (() => {{
      const endpoint = {endpoint};
      const p256dh = {p256dh};
      const auth = {auth};
      {preset}
      const stored = () => {{ try {{ return localStorage.getItem("egzo.e2e.push") === "1"; }} catch {{ return false; }} }};
      const setStored = (on) => {{ try {{ on ? localStorage.setItem("egzo.e2e.push", "1") : localStorage.removeItem("egzo.e2e.push"); }} catch {{}} }};
      const keyHex = () => {{ try {{ return localStorage.getItem("egzo.e2e.pushkey") || ""; }} catch {{ return ""; }} }};
      const keyBytes = () => {{
        const hex = keyHex();
        if (!hex) return null;
        const out = new Uint8Array(hex.length / 2);
        for (let i = 0; i < out.length; i++) out[i] = parseInt(hex.slice(i * 2, i * 2 + 2), 16);
        return out;
      }};
      const storeKey = (key) => {{
        if (!key) return;
        const bytes = key instanceof ArrayBuffer ? new Uint8Array(key) : new Uint8Array(key.buffer, key.byteOffset, key.byteLength);
        const hex = Array.from(bytes, (b) => b.toString(16).padStart(2, "0")).join("");
        try {{ localStorage.setItem("egzo.e2e.pushkey", hex); }} catch {{}}
      }};
      window.__egzoPushUnsubscribes = 0;
      const make = () => ({{
        endpoint,
        expirationTime: null,
        options: {{ userVisibleOnly: true, applicationServerKey: keyBytes() }},
        toJSON() {{ return {{ endpoint, expirationTime: null, keys: {{ p256dh, auth }} }}; }},
        async unsubscribe() {{
          const had = stored();
          setStored(false);
          try {{ localStorage.removeItem("egzo.e2e.pushkey"); }} catch {{}}
          window.__egzoPushUnsubscribes++;
          return had;
        }},
      }});
      const proto = PushManager.prototype;
      proto.getSubscription = async function () {{ return stored() ? make() : null; }};
      proto.subscribe = async function (options) {{
        setStored(true);
        storeKey(options && options.applicationServerKey);
        window.__egzoPushSubscribe = {{ userVisibleOnly: !!(options && options.userVisibleOnly), hasKey: !!(options && options.applicationServerKey) }};
        return make();
      }};
      Object.defineProperty(Notification, "permission", {{ configurable: true, get: () => "granted" }});
      Notification.requestPermission = async () => "granted";
    }})();
    """


def subscribe_in_account(page, hub, existing_key=None):
    """Signs in as admin with a fake browser push subscription and clicks Enable notifications on the account page."""
    sub = hub.world("push-sub")
    page.add_init_script(push_stub_script(sub, existing_key=existing_key))
    sign_in(page, hub, "admin")
    page.goto(hub.url + "/settings/account")
    expect(page.get_by_test_id("enable-push")).to_be_visible()
    page.get_by_test_id("enable-push").click()
    expect(page.get_by_test_id("disable-push")).to_be_visible()
    assert page.evaluate("window.__egzoPushSubscribe") == {"userVisibleOnly": True, "hasKey": True}
    wait_until(lambda: hub.world("push-subscriptions"), "the subscription to be stored")
    return sub


def test_a_pending_job_approval_sends_a_push_carrying_no_job_details(single_hub, page):
    sub = subscribe_in_account(page, single_hub)
    single_hub.world(
        "job-request", project="web", agent="coder-1", job="job-secret-7", request="req-secret-hash",
        template="very-secret-template", command=["./deploy-internal.sh", "--prod"], files=["secret.sh"],
        secrets=["env/TOP_SECRET"], services=["prod-db"], bundle={"secret.sh": "#!/bin/sh\necho secret\n"},
    )
    pushes = wait_until(lambda: single_hub.world("pushes"), "the push to reach the fake push service")
    record = pushes[-1]
    assert record["path"] == "/push/e2e"
    assert record["contentEncoding"] == "aes128gcm"
    assert record["authorization"].startswith("vapid t=") and ", k=" in record["authorization"]
    assert record["ttl"]
    assert not record.get("decryptError"), record.get("decryptError")
    payload = json.loads(record["payload"])
    assert set(payload.keys()) == {"title", "body", "url"}
    assert payload["title"] == "Something needs you"
    assert payload["url"] == "/inbox"
    assert "something needs you" in payload["title"].lower() + " " + payload["body"].lower()
    raw = record["payload"]
    for secret in ["very-secret-template", "./deploy-internal.sh", "job-secret-7", "req-secret-hash", "env/TOP_SECRET", "prod-db", "secret.sh", "coder-1"]:
        assert secret not in raw, f"the push carries job details ({secret}): {raw}"
    # The subscription is still there, and no push is sent twice for the same pending request.
    pushes_count = len(pushes)
    single_hub.world(
        "job-request", project="web", agent="coder-1", job="job-secret-7", request="req-secret-hash",
        template="very-secret-template", command=["./deploy-internal.sh", "--prod"],
    )
    time.sleep(0.4)
    assert len(single_hub.world("pushes")) == pushes_count


def test_a_browser_subscription_with_another_vapid_key_is_replaced_on_opt_in(single_hub, page):
    # Simulates a browser that kept an old subscription after hub.db (and its VAPID keys) was replaced: enabling again replaces it.
    subscribe_in_account(page, single_hub, existing_key="000102030405060708090a0b0c0d0e0f101112131415161718191a1b1c1d1e1f")
    assert page.evaluate("window.__egzoPushUnsubscribes") == 1
    subscriptions = single_hub.world("push-subscriptions")
    assert len(subscriptions) == 1 and subscriptions[0]["endpoint"] == single_hub.world("push-sub")["endpoint"]


def test_opening_the_account_page_does_not_move_another_users_subscription(single_hub, page):
    sub = subscribe_in_account(page, single_hub)
    # Another person signs in on the same browser while the subscription is still stored for admin.
    page.context.clear_cookies()
    page.goto(single_hub.url + "/login")
    sign_in(page, single_hub, "alice")
    page.goto(single_hub.url + "/settings/account")
    expect(page.get_by_test_id("enable-push")).to_be_visible()
    expect(page.get_by_test_id("disable-push")).to_have_count(0)
    stored = single_hub.world("push-subscriptions")
    assert len(stored) == 1 and stored[0]["user"] == "admin", f"opening the account page moved the subscription: {stored}"
    # Only an explicit opt-in by alice takes the browser subscription over.
    page.get_by_test_id("enable-push").click()
    expect(page.get_by_test_id("disable-push")).to_be_visible()
    stored = wait_until(lambda: single_hub.world("push-subscriptions"), "alice's opt-in to be stored")
    assert len(stored) == 1 and stored[0]["user"] == "alice" and stored[0]["endpoint"] == sub["endpoint"]


def test_the_subscription_is_removed_at_sign_out(single_hub, page):
    subscribe_in_account(page, single_hub)
    expect(page.get_by_test_id("disable-push")).to_be_visible()
    page.get_by_role("button", name="Sign out").click()
    expect(page.get_by_role("button", name="Sign in", exact=True)).to_be_visible()
    assert wait_until(lambda: single_hub.world("push-subscriptions") == [], "the subscription to be removed at sign-out")
    assert page.evaluate("localStorage.getItem('egzo.e2e.push')") is None
    # A pending approval after sign-out sends no push.
    single_hub.world("job-request", project="web", agent="coder-1", job="job-after-signout", request="req-after")
    time.sleep(0.4)
    assert single_hub.world("pushes") == []
