// Addresses an agent controls, from its chat or its terminal, become links only when they lead to a web page: http or https. Anything else
// (javascript:, data:, file:, a relative address) is shown as text and never opened.
import type { ILinkHandler } from "@xterm/xterm";

/** The address as a link may point to it, or null when it is not an http or https one. */
export function webHref(address: string): string | null {
  try {
    const url = new URL(address);
    return url.protocol === "http:" || url.protocol === "https:" ? url.href : null;
  } catch {
    return null;
  }
}

/** Opens what a terminal's OSC 8 hyperlink points to, after asking, when it is a web page; other links do nothing. */
export function terminalLinkHandler(
  open: (href: string) => void = (href) => window.open(href, "_blank", "noopener,noreferrer"),
  confirm: (message: string) => boolean = (message) => window.confirm(message),
): ILinkHandler {
  return {
    allowNonHttpProtocols: false,
    activate(_event, text) {
      const href = webHref(text);
      if (href && confirm(`Open ${href}? A program in the terminal wrote this link.`)) open(href);
    },
  };
}
