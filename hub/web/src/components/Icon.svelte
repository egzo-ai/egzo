<script lang="ts">
  import type { SVGAttributes } from "svelte/elements";
  // width and height place it inside another svg, where the stylesheet's size does not apply
  let { name, size, ...rest }: { name: string; size?: "sm" } & SVGAttributes<SVGSVGElement> = $props();
</script>

<svg class="icon" aria-hidden="true" data-size={size} {...rest}><use href="#i-{name}" /></svg>
