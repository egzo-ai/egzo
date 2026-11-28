<script lang="ts">
  import { app } from "../lib/app.svelte";
  import { releaseNote } from "../lib/format";
  import type { Refusal } from "../lib/types";

  // The egzo a project runs, as its link last said, next to the hub's: one older than the hub's is marked, and a project whose connection the
  // hub or its link refused (protocols that do not match) says so, with why in its title.
  let { release, refused }: { release: string; refused?: Refusal } = $props();
  const hub = $derived(app.account.version || "dev");
  const note = $derived(releaseNote(release, hub));
</script>

<span class="release" data-testid="release" title="the egzo this project runs; this hub runs {hub}">egzo {note.text}</span>{#if note.older}
  <span class="pill" data-s="warn" data-testid="older-release" title="older than this hub's egzo {hub}: upgrade egzo on the project's machine, then run egzo project up">older</span>{/if}{#if refused}
  <span class="pill" data-s="error" data-testid="refused" title={refused.reason}>incompatible</span>{/if}

<style>
  .release { white-space: nowrap; }
</style>
