// The hub as a PWA: the service worker registration, and Web Push opt-in per browser. The service worker caches only the hashed
// Vite assets; it never caches API responses or events, and shows a "hub unreachable" page offline.

/** Registers the service worker in production builds, and checks for a new one when the app becomes visible. */
export function registerServiceWorker(): void {
  if (import.meta.env.DEV || !("serviceWorker" in navigator)) return;
  const register = () => {
    navigator.serviceWorker
      .register("/sw.js")
      .then((registration) => {
        void registration.update().catch(() => {});
        document.addEventListener("visibilitychange", () => {
          if (!document.hidden) void registration.update().catch(() => {});
        });
      })
      .catch(() => {
        /* service workers are unavailable (insecure context, private mode): the app still works */
      });
  };
  if (document.readyState === "complete") register();
  else window.addEventListener("load", register, { once: true });
}

/** Whether this browser can subscribe to Web Push here. Service workers and notifications need HTTPS (localhost works). */
export function pushSupported(): boolean {
  return "serviceWorker" in navigator && "PushManager" in window && "Notification" in window && window.isSecureContext;
}

export function notificationPermission(): NotificationPermission | "unsupported" {
  return "Notification" in window ? Notification.permission : "unsupported";
}

function urlBase64ToUint8Array(base64: string): Uint8Array<ArrayBuffer> {
  const padding = "=".repeat((4 - (base64.length % 4)) % 4);
  const normalized = (base64 + padding).replace(/-/g, "+").replace(/_/g, "/");
  const raw = atob(normalized);
  const out = new Uint8Array(new ArrayBuffer(raw.length));
  for (let i = 0; i < raw.length; i++) out[i] = raw.charCodeAt(i);
  return out;
}

/** The service worker registration, if one is active or coming up; never waits forever when the hub has no worker (for example
 * `npm run dev`, a browser that blocks service workers, or a failed registration behind a self-signed certificate). */
async function pushRegistration(): Promise<ServiceWorkerRegistration | null> {
  if (!("serviceWorker" in navigator)) return null;
  try {
    const existing = await navigator.serviceWorker.getRegistration();
    if (existing) return existing;
  } catch {
    /* the browser refused to show its registrations */
  }
  return Promise.race([
    navigator.serviceWorker.ready.catch(() => null),
    new Promise<null>((resolve) => setTimeout(() => resolve(null), 1500)),
  ]);
}

/** The subscription this browser already holds, if any. */
export async function currentPushSubscription(): Promise<PushSubscription | null> {
  if (!pushSupported()) return null;
  const registration = await pushRegistration();
  return registration ? registration.pushManager.getSubscription() : null;
}

function sameKey(existing: ArrayBuffer | ArrayBufferView | null | undefined, expected: Uint8Array): boolean {
  if (!existing) return false;
  const bytes = existing instanceof ArrayBuffer ? new Uint8Array(existing) : new Uint8Array(existing.buffer, existing.byteOffset, existing.byteLength);
  if (bytes.length !== expected.length) return false;
  for (let i = 0; i < bytes.length; i++) if (bytes[i] !== expected[i]) return false;
  return true;
}

/** Opts this browser in: asks for permission and subscribes with the hub's VAPID public key. A subscription made with another
 * key (for example before hub.db was replaced) is replaced, not reused. */
export async function subscribePush(publicKey: string): Promise<PushSubscription> {
  if (!pushSupported()) throw new Error("This browser cannot show notifications.");
  const permission = await Notification.requestPermission();
  if (permission !== "granted") throw new Error("Notifications are blocked in this browser.");
  const registration = await pushRegistration();
  if (!registration) throw new Error("Notifications need the hub's service worker; reload the page and try again.");
  const applicationServerKey = urlBase64ToUint8Array(publicKey);
  const existing = await registration.pushManager.getSubscription();
  if (existing) {
    if (sameKey(existing.options.applicationServerKey, applicationServerKey)) return existing;
    await existing.unsubscribe();
  }
  return registration.pushManager.subscribe({ userVisibleOnly: true, applicationServerKey });
}

/** The shape POST /api/v1/me/push takes. */
export function subscriptionPayload(sub: PushSubscription): { endpoint: string; keys: { p256dh: string; auth: string } } {
  const data = typeof sub.toJSON === "function" ? sub.toJSON() : { endpoint: sub.endpoint, keys: undefined };
  return {
    endpoint: data.endpoint ?? sub.endpoint,
    keys: { p256dh: data.keys?.p256dh ?? "", auth: data.keys?.auth ?? "" },
  };
}
