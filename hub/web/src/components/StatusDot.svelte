<script lang="ts">
  import type { StatusKind } from "../lib/agentstatus";

  let { kind, title }: { kind: StatusKind; title?: string } = $props();
</script>

<span class="dot" data-s={kind} {title} aria-hidden="true"></span>
