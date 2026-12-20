// How an agent is reached from the hub's lists and details (issue #518): the Rich UI chat outranks the terminal. The terminal stays
// available, an icon beside a Chat action and the whole button only where there is no chat; a phone never opens a terminal on its own
// after a spawn, since it is the hardest place to use one.

/** Chat is an agent's main row action when it was spawned with the Rich UI and has been made (an id). */
export function chatFirst(a: { id: string; richUI?: boolean }): boolean {
  return !!a.richUI && !!a.id;
}

/** Attach is icon-only beside a Chat action, and on a phone card, where a label takes the first line's width. */
export function attachIconOnly(richChat: boolean, phone: boolean): boolean {
  return richChat || phone;
}

/** Rich UI is pre-checked in the spawn form for a template that offers it, and cleared for one that does not. */
export function richUIPrechecked(offered: boolean): boolean {
  return offered;
}

/** A spawn opens its terminal only on a computer, and only for an agent that is neither unattended nor Rich UI. */
export function autoOpensTerminal(unattended: boolean, richUI: boolean, phone: boolean): boolean {
  return !unattended && !richUI && !phone;
}
