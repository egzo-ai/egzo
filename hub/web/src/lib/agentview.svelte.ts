import type { AgentAnswer, AgentResources } from "./types";

/** The agent a page is showing, for its details: the panel is part of the app's layout, not of the page, so it reads what the page
 *  polled rather than polling the same agent twice. */
export const agentView = $state<{
  project: string;
  /** The agent's id. */
  agent: string;
  data: AgentAnswer | null;
  resources: AgentResources | null;
  /** The first read of its resources has not ended yet. */
  resourcesLoading: boolean;
}>({ project: "", agent: "", data: null, resources: null, resourcesLoading: false });
