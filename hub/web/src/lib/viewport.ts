import { PHONE_QUERY } from "./breakpoints";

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

/** Whether the keyboard is up: the visual viewport loses part of the layout viewport, or (with `interactive-widget=resizes-content`,
 *  where it does not) the layout viewport itself shrank by more than browser chrome does. Only a phone is asked: resizing a desktop
 *  window is not a keyboard. `baseline` is the layout height with the keyboard down. */
export function keyboardOpen(layoutHeight: number, vv: ViewportMetrics | null, baseline: number, phone: boolean): boolean {
  return keyboardOverlap(layoutHeight, vv) > 80 || (phone && baseline - layoutHeight > 120);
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
  // a resized layout viewport is only the keyboard on a phone, not a desktop window dragged smaller
  const phone = () =>
    typeof navigator !== "undefined" &&
    navigator.maxTouchPoints > 0 &&
    typeof window.matchMedia === "function" &&
    window.matchMedia(PHONE_QUERY).matches;
  let baseline = window.innerHeight;
  const update = () => {
    const open = keyboardOpen(window.innerHeight, vv, baseline, phone());
    root.toggleAttribute("data-keyboard", open);
    // with resizes-content the layout viewport already shrank: the app's own height is right, and the variable would fight it
    if (keyboardOverlap(window.innerHeight, vv) > 80) root.style.setProperty("--app-height", `${Math.round(vv.offsetTop + vv.height)}px`);
    else root.style.removeProperty("--app-height");
    if (!open) baseline = window.innerHeight;
  };
  const reset = () => {
    baseline = window.innerHeight;
    update();
  };
  update();
  vv.addEventListener("resize", update);
  vv.addEventListener("scroll", update);
  window.addEventListener("resize", update);
  window.addEventListener("orientationchange", reset);
  return () => {
    vv.removeEventListener("resize", update);
    vv.removeEventListener("scroll", update);
    window.removeEventListener("resize", update);
    window.removeEventListener("orientationchange", reset);
    root.style.removeProperty("--app-height");
    root.removeAttribute("data-keyboard");
  };
}
