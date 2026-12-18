import { describe, expect, it } from "vitest";
import sprite from "./icons.svg?raw";

// The sprite is in the page (App.svelte), so its ids share the document with the app's: a field with an icon's id takes the label of
// neither, as an input "i-user" did when an icon of that name came.
const sources = import.meta.glob("../**/*.svelte", { query: "?raw", import: "default", eager: true }) as Record<string, string>;

describe("icons", () => {
  it("have ids no element of the app has", () => {
    const icons = new Set([...sprite.matchAll(/<symbol id="([^"]+)"/g)].map((m) => m[1]));
    const clashes = Object.entries(sources).flatMap(([file, text]) =>
      [...text.matchAll(/\bid="([^"{}]+)"/g)].map((m) => m[1]).filter((id) => icons.has(id)).map((id) => `${file}: ${id}`));
    expect(Object.keys(sources).length).toBeGreaterThan(20);
    expect(clashes).toEqual([]);
  });
});
