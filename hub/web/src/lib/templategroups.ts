import type { Agent, Template } from "./types";

/** The agents of one template, as the project's Agents page shows them. */
export interface TemplateGroup {
  /** The template's name; "" for the agents made from no template. */
  name: string;
  /** Whether the project publishes it: a template it no longer has is retired, its agents still run on what it was. */
  published: boolean;
  /** What it gives an agent, once read from the project's spec. */
  detail?: Template;
  agents: Agent[];
}

/** The agents by template: each template the project publishes, in its order, even with no agent; then the retired templates that
 * still have agents, in the order of their first agent; then the agents made from no template. */
export function templateGroups(published: string[], agents: Agent[], templates: Template[] | null): TemplateGroup[] {
  const names = [...published];
  for (const a of agents) if (a.template && !names.includes(a.template)) names.push(a.template);
  const out: TemplateGroup[] = names.map((name) => ({
    name,
    published: published.includes(name),
    detail: templates?.find((t) => t.name === name),
    agents: agents.filter((a) => a.template === name),
  }));
  const loose = agents.filter((a) => !a.template);
  if (loose.length) out.push({ name: "", published: false, detail: undefined, agents: loose });
  return out;
}

/** What says the templates' details are to be read again: their names, and the hash of each, which changes when `egzo project up`
 * changes a template under the same name (another harness or model). */
export function templatesKey(published: string[], hashes: Record<string, string> | undefined): string {
  return published.map((t) => `${t}=${hashes?.[t] ?? ""}`).join(",");
}
