/** Run `load` now and every few seconds while the tab is visible (the Page Visibility API), and as soon as it is visible again when a load
 * is due; calls never overlap. Returns the function that stops it. */
export function poll(load: () => Promise<void>, ms = 3000): () => void {
  let stopped = false;
  let busy = false;
  let last = 0;
  const tick = async () => {
    if (stopped || busy) return;
    busy = true;
    last = Date.now();
    try {
      await load();
    } catch {
      /* the page shows what the last good load said */
    } finally {
      busy = false;
    }
  };
  void tick();
  const timer = window.setInterval(() => {
    if (!document.hidden) void tick();
  }, ms);
  const shown = () => {
    if (!document.hidden && Date.now() - last >= ms) void tick();
  };
  document.addEventListener("visibilitychange", shown);
  return () => {
    stopped = true;
    window.clearInterval(timer);
    document.removeEventListener("visibilitychange", shown);
  };
}
