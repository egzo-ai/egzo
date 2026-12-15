// The search on the Users page: it runs in the browser, on the list the hub already sent.

/** Whether a person matches what is typed: every word is in their username or display name, in any case. Nothing typed matches all. */
export function matchesUser(user: { username: string; name: string }, query: string): boolean {
  const text = `${user.username} ${user.name}`.toLowerCase();
  return query.toLowerCase().split(/\s+/).filter(Boolean).every((word) => text.includes(word));
}

/** The staff views' short notification status for a person: "notifications: N devices" or "off". */
export function pushSummary(devices: number): string {
  if (!devices) return "off";
  return `notifications: ${devices} ${devices === 1 ? "device" : "devices"}`;
}
