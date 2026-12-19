<script lang="ts">
  // A moment, said the friendly way ("3 days ago", "in 2 h"), with its full timestamp in the tooltip. Audit logs keep the full
  // timestamp in the open instead.
  import { ago, stamp, until } from "../lib/format";

  let { at, never = "never", prefix = "" }: { at?: string | null; never?: string; prefix?: string } = $props();

  const valid = $derived(!!at && !isNaN(+new Date(at)) && +new Date(at) > 0);
  const future = $derived(valid && +new Date(at!) > Date.now());
</script>

{#if valid}<time datetime={at} title={stamp(at!)}>{prefix}{future ? until(at!) : ago(at!)}</time>{:else}{never}{/if}
