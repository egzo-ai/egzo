<script lang="ts">
  // The blue suit, in its own colours in both themes: its head at the size of a line of text (the drawing of public/favicon.svg), the whole
  // character, waving, where there is room (32px and up; design/logo/egzo-mark-*.svg).
  let { full = false }: { full?: boolean } = $props();
</script>

{#if full}
<svg viewBox="1.6 1.6 122 120.4" aria-hidden="true" class="logo-mark">
  <g>
  <path d="M64 26V12" fill="none" stroke="#2457d6" stroke-width="5" stroke-linecap="round" stroke-linejoin="round"/>
  <circle cx="64" cy="10" r="8" fill="#FF4F5E"/>
  <path d="M48 98V110M80 98V110" fill="none" stroke="#2457d6" stroke-width="17" stroke-linecap="round" stroke-linejoin="round"/>
  <rect x="30" y="106" width="30" height="16" rx="8" fill="#ffc928"/>
  <rect x="68" y="106" width="30" height="16" rx="8" fill="#ffc928"/>
  <path d="M32 66Q14 70 14 84" fill="none" stroke="#2457d6" stroke-width="15" stroke-linecap="round" stroke-linejoin="round"/>
  <circle cx="24.2466" cy="97.2209" r="5.2" fill="#ffc928"/>
  <circle cx="14" cy="92" r="12" fill="#ffc928"/>
  <path d="M7.6 79.4L22.5 80.7" fill="none" stroke="#3d7bff" stroke-width="7" stroke-linecap="round" stroke-linejoin="round"/>
  <g>
  <path d="M96 66Q115 60 112 42" fill="none" stroke="#2457d6" stroke-width="15" stroke-linecap="round" stroke-linejoin="round"/>
  <circle cx="100.002" cy="24.6377" r="5.2" fill="#ffc928"/>
  <circle cx="111" cy="28" r="12" fill="#ffc928"/>
  <path d="M119.5 39.3L104.6 40.6" fill="none" stroke="#3d7bff" stroke-width="7" stroke-linecap="round" stroke-linejoin="round"/>
  </g>
  <rect x="22" y="20" width="84" height="86" rx="36" fill="#3d7bff"/>
  <circle cx="64" cy="57" r="33" fill="#FFFFFF"/>
  <circle cx="64" cy="57" r="26" fill="#0B1212"/>
  <path d="M44 72V64A20 20 0 0 1 84 64V72A25 25 0 0 1 44 72Z" fill="#ff9500"/>
  <g>
  <circle cx="54.4" cy="62" r="8.6" fill="#FFFFFF"/>
  <circle cx="55.6" cy="61.6" r="5" fill="#0B1212"/>
  <circle cx="73.6" cy="62" r="8.6" fill="#FFFFFF"/>
  <circle cx="74.8" cy="61.6" r="5" fill="#0B1212"/>
  </g>
  </g>
</svg>
{:else}
<svg viewBox="0 0 16 16" aria-hidden="true" class="logo-mark">
  <rect x="7" y="0" width="2" height="3" rx=".6" fill="#FF4F5E"/>
  <rect x="0" y="2" width="16" height="14" rx="5" fill="#3D7BFF"/>
  <rect x="2" y="4" width="12" height="10" rx="4" fill="#0B1212"/>
  <path d="M3 13V9A3 3 0 0 1 6 6H10A3 3 0 0 1 13 9V11A3 3 0 0 1 10 14H6A3 3 0 0 1 3 11Z" fill="#FF9500"/>
  <rect x="4" y="8" width="3" height="3" rx="1" fill="#fff"/>
  <rect x="9" y="8" width="3" height="3" rx="1" fill="#fff"/>
  <rect x="5" y="9" width="2" height="2" rx=".3" fill="#0B1212"/>
  <rect x="10" y="9" width="2" height="2" rx=".3" fill="#0B1212"/>
</svg>
{/if}
