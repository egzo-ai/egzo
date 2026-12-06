/** A poll: the function that stops it, and `soon`, which asks for a load after `delay` ms (again later when asked again meanwhile). */
export type Poll = (() => void) & { soon: (delay?: number) => void };

/** Run `load` now and every few seconds while the tab is visible (the Page Visibility API), and as soon as it is visible again when a load
 * is due; calls never overlap: one asked for while another runs follows it. Returns the function that stops it, with `soon`. */
export function poll(load: () => Promise<void>, ms = 3000): Poll {
  let stopped = false;
  let busy = false;
  let again = false;
  let last = 0;
  let pending = 0;
  const tick = async () => {
    if (stopped) return;
    if (busy) {
      again = true;
      return;
    }
    busy = true;
    last = Date.now();
    try {
      await load();
    } catch {
      /* the page shows what the last good load said */
    } finally {
      busy = false;
    }
    if (again) {
      again = false;
      void tick();
    }
  };
  void tick();
  const timer = window.setInterval(() => {
    if (!document.hidden && !busy) void tick();
  }, ms);
  const shown = () => {
    if (!document.hidden && Date.now() - last >= ms) void tick();
  };
  document.addEventListener("visibilitychange", shown);
  const stop = () => {
    stopped = true;
    window.clearInterval(timer);
    window.clearTimeout(pending);
    document.removeEventListener("visibilitychange", shown);
  };
  const soon = (delay = 2000) => {
    window.clearTimeout(pending);
    pending = window.setTimeout(() => void tick(), delay);
  };
  return Object.assign(stop, { soon });
}
