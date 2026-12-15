<script lang="ts">
  import { api } from "../lib/api";
  import { app, errorText, refreshSession, toast } from "../lib/app.svelte";
  import { ask } from "../lib/confirm.svelte";
  import { nav } from "../lib/router.svelte";
  import { failureText } from "../lib/signin";
  import { currentPushSubscription, notificationPermission, pushSupported, subscribePush, subscriptionPayload } from "../lib/pwa";
  import type { ChatAccount, Identity, PushDevice } from "../lib/types";
  import { ago, stamp } from "../lib/format";
  import PersonCell from "../components/PersonCell.svelte";

  const params = $derived(new URLSearchParams(nav.path.split("?")[1] ?? ""));
  const error = $derived(failureText(params.get("error")));
  const linked = $derived(params.get("linked") === "1");
  let busy = $state(false);

  const current = $derived(app.account.identities.find((i) => i.current));
  const former = $derived(app.account.identities.filter((i) => !i.current));
  // a way to sign in is a password (while local login is on) or an account at the current provider
  const ways = $derived((app.account.hasPassword ? 1 : 0) + (current ? 1 : 0));

  let chats = $state<ChatAccount[]>([]);
  const loadChats = () => api.chatAccounts().then((list) => (chats = list), () => {});

  // Notifications are opt-in per browser: the browser holds the subscription, and the hub keeps it for this user.
  const supported = pushSupported();
  let subscribed = $state(false);
  let permission = $state(notificationPermission());
  let pushBusy = $state(false);
  let localEndpoint = $state<string | null>(null);
  let devices = $state<PushDevice[]>([]);
  let testing = $state("");

  async function loadDevices(endpoint = localEndpoint) {
    try {
      devices = await api.pushDevices(endpoint ?? undefined);
    } catch {
      devices = [];
    }
  }

  async function refreshPush() {
    permission = notificationPermission();
    if (!supported) {
      await loadDevices(null);
      return;
    }
    try {
      const sub = await currentPushSubscription();
      localEndpoint = sub?.endpoint ?? null;
      if (!sub) {
        subscribed = false;
        await loadDevices(null);
        return;
      }
      // A browser subscription belongs to whoever opted it in here: another user on this browser sees it as off until they click Enable.
      const { ownership } = await api.pushStatus(sub.endpoint);
      if (ownership === "none") {
        // The device was removed (or pruned): release the browser subscription and return to the initial state.
        await sub.unsubscribe();
        localEndpoint = null;
        subscribed = false;
        await loadDevices(null);
        return;
      }
      // "other" belongs to another user on this browser: show notifications off for this user and leave it untouched.
      subscribed = ownership === "me";
      if (subscribed) await api.subscribePush(subscriptionPayload(sub));
      await loadDevices(sub.endpoint);
    } catch {
      subscribed = false;
      await loadDevices(localEndpoint);
    }
  }

  async function enablePush() {
    pushBusy = true;
    try {
      const { publicKey } = await api.pushOptions();
      const sub = await subscribePush(publicKey);
      await api.subscribePush(subscriptionPayload(sub));
      localEndpoint = sub.endpoint;
      subscribed = true;
      toast("Notifications enabled on this browser");
      await loadDevices(localEndpoint);
    } catch (e) {
      toast(errorText(e), "error");
    } finally {
      permission = notificationPermission();
      pushBusy = false;
    }
  }

  async function disablePush() {
    pushBusy = true;
    try {
      const sub = await currentPushSubscription();
      await api.unsubscribePush(sub?.endpoint);
      if (sub) await sub.unsubscribe();
      localEndpoint = null;
      subscribed = false;
      toast("Notifications turned off on this browser");
      await loadDevices(null);
    } catch (e) {
      toast(errorText(e), "error");
    } finally {
      pushBusy = false;
    }
  }

  async function removeDevice(d: PushDevice) {
    const ok = await ask({
      title: `Remove ${d.name}?`,
      lines: ["It stops receiving notifications for this account. You can enable notifications on it again from this page."],
      confirm: "Remove",
    });
    if (!ok) return;
    try {
      await api.deletePushDevice(d.id);
      toast("Device removed");
      await refreshPush();
    } catch (e) {
      toast(errorText(e), "error");
    }
  }

  async function testDevice(d: PushDevice) {
    testing = d.id;
    try {
      await api.testPushDevice(d.id);
      toast(`Test notification sent to ${d.name}`);
    } catch (e) {
      toast(errorText(e), "error");
    } finally {
      testing = "";
      await loadDevices();
    }
  }

  function lastDelivery(d: PushDevice): string {
    const success = d.lastSuccessAt ? +new Date(d.lastSuccessAt) : 0;
    const failure = d.lastFailureAt ? +new Date(d.lastFailureAt) : 0;
    if (!success && !failure) return "never delivered";
    if (success >= failure) return `delivered ${ago(d.lastSuccessAt!)}`;
    const status = d.lastFailureStatus ? String(d.lastFailureStatus) : "network error";
    return `failing since ${ago(d.lastFailureAt!)} (${status})`;
  }

  const subscribedDay = (iso: string) => {
    const date = new Date(iso);
    return isNaN(+date) ? "" : date.toLocaleDateString(undefined, { year: "numeric", month: "short", day: "numeric" });
  };

  $effect(() => {
    void refreshSession().catch(() => {});
    void loadChats();
    void refreshPush();
  });

  async function unlinkChat(c: ChatAccount) {
    const ok = await ask({
      title: `Unlink ${c.name}?`,
      lines: [`What this ${c.bridge} account says no longer reaches your agents, until you link it again from the chat.`],
      confirm: "Unlink",
    });
    if (!ok) return;
    try {
      await api.unlinkChatAccount(c.bridge, c.account);
      toast("Unlinked");
      await loadChats();
    } catch (e) {
      toast(errorText(e), "error");
    }
  }

  async function link() {
    busy = true;
    try {
      const { url } = await api.link();
      location.assign(url);
    } catch (e) {
      toast(errorText(e), "error");
      busy = false;
    }
  }

  async function unlink(i: Identity) {
    const ok = await ask({
      title: `Unlink ${i.email || i.issuer}?`,
      lines: i.current
        ? [`You will no longer sign in with this account at ${app.account.sso}.`, "Sessions you opened with it end, and their terminals close."]
        : [`This account is at ${i.issuer}, which is not the hub's login provider any more: it cannot sign in.`],
      confirm: "Unlink",
    });
    if (!ok) return;
    try {
      await api.unlink(i.id);
      toast("Unlinked");
      await refreshSession();
    } catch (e) {
      toast(errorText(e), "error");
    }
  }
</script>

<div style="display:grid;gap:var(--space-4)" data-testid="account">
  {#if error}<div class="banner" role="alert"><span class="tag">✕ Not linked</span><div class="body">{error}</div></div>{/if}
  {#if linked}<div class="banner" role="status"><span class="tag">✓ Linked</span><div class="body">You can now sign in with {app.account.sso}.</div></div>{/if}
  {#if app.user}<p style="margin:0"><PersonCell user={app.user} me /></p>{/if}

  <section class="panel" aria-labelledby="ways-in">
    <header><h2 class="h-section" id="ways-in">How you sign in</h2></header>
    <div class="pad" style="display:grid;gap:var(--space-3)">
      {#if app.account.hasPassword}<p style="margin:0">With a password, as <b>{app.user?.username}</b>.</p>{/if}
      {#if current}
        <p style="margin:0" data-testid="linked-as">Linked as <b>{current.email || current.name || current.id}</b> at {current.issuer}.
          <button class="btn" data-size="sm" data-variant="danger" disabled={ways < 2} title={ways < 2 ? "This is your last way to sign in" : ""} onclick={() => unlink(current)}>Unlink</button></p>
      {:else if app.account.sso}
        <p style="margin:0">
          <button class="btn" data-variant="primary" disabled={busy} onclick={link}>Link {app.account.sso}</button>
          <span class="muted">Sign in at the provider once; afterwards you can sign in with it here.</span>
        </p>
      {/if}
      {#each former as i (i.id)}
        <p style="margin:0" class="muted">{i.email || i.name || i.id} at {i.issuer} (not the current provider)
          <button class="btn" data-size="sm" onclick={() => unlink(i)}>Unlink</button></p>
      {/each}
      {#if !app.account.sso && !current}<p class="muted" style="margin:0">The hub has no single sign-on configured.</p>{/if}
    </div>
  </section>

  <section class="panel" aria-labelledby="notifications" data-testid="notifications">
    <header><h2 class="h-section" id="notifications">Notifications</h2></header>
    <div class="pad" style="display:grid;gap:var(--space-3)">
      {#if !supported}
        <p class="muted" style="margin:0">Notifications need a browser with Web Push, served over HTTPS (localhost works for development).</p>
      {:else if permission === "denied"}
        <p style="margin:0">Notifications are blocked for this site in your browser. Allow them in the browser's site settings, then reload.</p>
      {:else if subscribed}
        <p style="margin:0">
          <button class="btn" data-variant="danger" data-size="sm" disabled={pushBusy} onclick={disablePush} data-testid="disable-push">Turn off notifications</button>
          <span class="muted">on this browser</span>
        </p>
      {:else}
        <p style="margin:0">
          <button class="btn" data-variant="primary" data-size="sm" disabled={pushBusy} onclick={enablePush} data-testid="enable-push">Enable notifications</button>
          <span class="muted">on this browser</span>
        </p>
      {/if}
      <p class="muted" style="margin:0">A notification says only that something needs you, with a link to the inbox: no job details and no secrets. Enable it on each browser you use, and turn it off here or simply sign out.</p>
      {#if devices.length}
        <div class="table-wrap">
          <table class="table" data-testid="push-devices">
            <thead><tr><th>Device</th><th>Subscribed</th><th>Last delivery</th><th><span class="sr-only">Actions</span></th></tr></thead>
            <tbody>
              {#each devices as d (d.id)}
                <tr data-device={d.id}>
                  <td><b>{d.name}</b>{#if d.thisBrowser}&nbsp;<span class="badge" data-testid="this-browser">this browser</span>{/if}</td>
                  <td class="muted">{subscribedDay(d.subscribedAt)}</td>
                  <td class="muted" data-testid="last-delivery">{lastDelivery(d)}</td>
                  <td class="actions">
                    <span class="btn-group">
                      <button class="btn" data-size="sm" disabled={testing === d.id} aria-label="Send test notification to {d.name}" data-testid="test-device" onclick={() => testDevice(d)}>Send test</button>
                      <button class="btn" data-variant="danger" data-size="sm" aria-label="Remove {d.name}" data-testid="remove-device" onclick={() => removeDevice(d)}>Remove</button>
                    </span>
                  </td>
                </tr>
              {/each}
            </tbody>
          </table>
        </div>
      {:else}
        <p class="muted" style="margin:0" data-testid="no-push-devices">No device receives notifications for this account yet.</p>
      {/if}
    </div>
  </section>

  <section class="panel" aria-labelledby="chats" data-testid="chat-accounts">
    <header><h2 class="h-section" id="chats">Chat accounts</h2></header>
    <div class="pad" style="display:grid;gap:var(--space-3)">
      {#each chats as c (c.bridge + c.account)}
        <p style="margin:0"><b>{c.name}</b> on {c.bridge}, linked {stamp(c.linked)}
          <button class="btn" data-size="sm" data-variant="danger" onclick={() => unlinkChat(c)}>Unlink</button></p>
      {:else}
        <p class="muted" style="margin:0">None. To talk to your agents from a chat, run its register command there (on Discord, <code>/egzo register</code>) and open the link it gives you.</p>
      {/each}
    </div>
  </section>
</div>
