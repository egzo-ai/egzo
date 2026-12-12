/** What the visual viewport says, as much as the keyboard logic needs. */
export interface ViewportMetrics {
  height: number;
  offsetTop: number;
  scale: number;
}

/** How much of the layout viewport an on-screen keyboard covers, in CSS pixels. 0 when there is none, or when the page is pinched:
 *  a zoom shrinks the visual viewport too, and is not a keyboard. */
export function keyboardOverlap(layoutHeight: number, vv: ViewportMetrics | null): number {
  if (!vv || vv.scale > 1.01) return 0;
  return Math.max(0, Math.round(layoutHeight - (vv.offsetTop + vv.height)));
}

/** Keep the app inside the visual viewport while a phone's keyboard is open. Returns the function that stops it.
 *
 *  The default (`interactive-widget=resizes-visual`, and iOS Safari) shrinks only the visual viewport for the keyboard: the layout
 *  viewport — and so `100dvh` and this app's flex column — keeps its height, and the composer stays at the old bottom, under the keys.
 *  While the keyboard is there the app is as tall as the visible bottom; when it closes the app goes back to the dynamic viewport.
 *  `index.html` also asks for `resizes-content`, where Chrome has already resized the layout viewport and the overlap is 0.
 */
export function startKeyboardViewport(): () => void {
  if (typeof window === "undefined" || !window.visualViewport) return () => {};
  const vv = window.visualViewport;
  const root = document.documentElement;
  const update = () => {
    const visibleBottom = Math.round(vv.offsetTop + vv.height);
    const open = keyboardOverlap(window.innerHeight, vv) > 80;
    root.toggleAttribute("data-keyboard", open);
    if (open) root.style.setProperty("--app-height", `${visibleBottom}px`);
    else root.style.removeProperty("--app-height");
  };
  update();
  vv.addEventListener("resize", update);
  vv.addEventListener("scroll", update);
  window.addEventListener("resize", update);
  window.addEventListener("orientationchange", update);
  return () => {
    vv.removeEventListener("resize", update);
    vv.removeEventListener("scroll", update);
    window.removeEventListener("resize", update);
    window.removeEventListener("orientationchange", update);
    root.style.removeProperty("--app-height");
    root.removeAttribute("data-keyboard");
  };
}
