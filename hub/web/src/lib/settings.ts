// A template's settings: block as the hub shows it: the harness's own keys, given to it verbatim (docs/harnesses.md, "Settings").

/** A key or a string as one line of a tooltip: one with a line break or another control character is written as JSON, so that it
 * cannot add a line that looks like another setting. */
function oneLine(text: string): string {
  return /[\u0000-\u001f\u007f\u2028\u2029]/.test(text) ? JSON.stringify(text) : text;
}

/** A template's settings: block as lines, one for each value that is not an object, by its dotted key: `permissions.defaultMode: default`.
 * A list is one value, written as JSON. */
export function settingLines(settings: Record<string, unknown>, prefix = ""): string[] {
  const lines: string[] = [];
  for (const key of Object.keys(settings).sort()) {
    const value = settings[key];
    const path = prefix ? `${prefix}.${oneLine(key)}` : oneLine(key);
    if (value && typeof value === "object" && !Array.isArray(value) && Object.keys(value).length) {
      lines.push(...settingLines(value as Record<string, unknown>, path));
    } else {
      lines.push(`${path}: ${typeof value === "string" ? oneLine(value) : JSON.stringify(value)}`);
    }
  }
  return lines;
}

/** How many keys the block sets at its top: what the template page counts, "2 keys", with every value in the tooltip. */
export function settingKeys(settings: Record<string, unknown>): number {
  return Object.keys(settings).length;
}
