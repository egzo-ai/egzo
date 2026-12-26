<script lang="ts">
  // The chat's connection to its agent, not the agent's status: a round hollow dot and plain words, never a status pill.
  // Connected is the disc alone; the words show when there is something to say.
  export type ConnectionState = "connected" | "connecting" | "waiting" | "reconnecting";

  let { state, testid = "chat-status" }: { state: ConnectionState; testid?: string } = $props();

  const words: Record<ConnectionState, string> = {
    connected: "Connected",
    connecting: "Connecting…",
    waiting: "Waiting for session…",
    reconnecting: "Reconnecting…",
  };
</script>

<span class="connection" data-state={state} data-testid={testid} role="status" title={words[state]}><span class="disc" aria-hidden="true"></span><span class:sr-only={state === "connected"}>{words[state]}</span></span>

<style>
  .connection { flex: none; display: inline-flex; align-items: center; gap: 6px; font-size: 13px; color: var(--text-2); white-space: nowrap; }
  .disc { width: 8px; height: 8px; border-radius: 50%; box-sizing: border-box; border: 1.5px solid var(--status-stopped); background: transparent; flex: none; }
  .connection[data-state="connected"] .disc { border-color: var(--status-running); }
  .connection[data-state="reconnecting"] .disc { border-color: var(--status-error); animation: conn-pulse 1.4s ease-in-out infinite; }
  .connection[data-state="connecting"] .disc { animation: conn-pulse 1.4s ease-in-out infinite; }
  @keyframes conn-pulse { 50% { opacity: 0.35; } }
  @media (prefers-reduced-motion: reduce) { .disc { animation: none !important; } }
</style>
