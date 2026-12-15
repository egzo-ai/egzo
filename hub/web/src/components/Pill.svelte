<script lang="ts">
  let { kind, label, testid, title }: { kind: string; label: string; testid?: string; title?: string } = $props();
</script>

<span class="pill" data-s={kind} data-testid={testid} {title}>{label}</span>
