// A template's settings: block as the hub shows it: the harness's own keys, given to it verbatim (docs/harnesses.md, "Settings").
/** A template's settings: block as lines, one for each value that is not an object, by its dotted key: `permissions.defaultMode: default`.
 * A list is one value, written as JSON. */
export function settingLines(settings: Record<string, unknown>, prefix = ""): string[] {
  const lines: string[] = [];
  for (const key of Object.keys(settings).sort()) {
    const value = settings[key];
    const path = prefix ? `${prefix}.${key}` : key;
    if (value && typeof value === "object" && !Array.isArray(value) && Object.keys(value).length) {
      lines.push(...settingLines(value as Record<string, unknown>, path));
    } else {
      lines.push(`${path}: ${typeof value === "string" ? value : JSON.stringify(value)}`);
    }
  }
  return lines;
}
