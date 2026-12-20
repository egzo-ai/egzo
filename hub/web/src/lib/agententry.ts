// Entering an agent from a spawn (issue #518): Rich UI is the default the template offers, and a phone never opens a terminal on its own
// after a spawn, since it is the hardest place to use one.

/** Rich UI is pre-checked in the spawn form for a template that offers it, and cleared for one that does not. */
export function richUIPrechecked(offered: boolean): boolean {
  return offered;
}

/** A spawn opens its terminal only on a computer, and only for an agent that is neither unattended nor Rich UI. */
export function autoOpensTerminal(unattended: boolean, richUI: boolean, phone: boolean): boolean {
  return !unattended && !richUI && !phone;
}
