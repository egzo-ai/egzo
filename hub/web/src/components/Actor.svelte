<script lang="ts">
  // Who did something, the same on every page: a person icon or an agent's box, then the name. An agent is always its box, coloured by
  // what it is doing where the hub knows it, crossed out once the project no longer has it; the bot icon is a template's. A person and an
  // agent can share a name; the icon, and the kind the hub sends (a user by id), tell them apart. The CLI acts for nobody on the hub: a dash.
  import { app } from "../lib/app.svelte";
  import { actorText } from "../lib/actors";
  import { href } from "../lib/router.svelte";
  import type { ActorRef } from "../lib/types";
  import { agentStatus } from "../lib/agentstatus";
  import Icon from "./Icon.svelte";
  import StatusDot from "./StatusDot.svelte";

  // project: an agent's name links to its page there, which a removed agent keeps with its history
  // you: say "you" for the signed-in person, where the line is about them (a terminal they hold)
  // operator: name the CLI's person, as a message's sender is; where it would own something (an agent, a task) it is nobody: a dash
  let { actor, project, you = false, operator = false }: { actor: ActorRef; project?: string; you?: boolean; operator?: boolean } = $props();
  // an agent the project no longer has, as the hub said: muted, its page still opens on its history
  const removed = $derived(actor.kind === "agent" && !!actor.removed);
  // the agent's status, from the project's list, which has every agent the project has
  const live = $derived(actor.kind === "agent" && project && actor.id ? app.projects.find((p) => p.id === project)?.agents.find((a) => a.id === actor.id) : undefined);
  const box = $derived(removed ? "gone" : live ? agentStatus(live).kind : "neutral");
  const me = $derived(actor.kind === "user" && !!app.user && (actor.id ? actor.id === app.user.id : actor.name === app.user.username));
</script>

{#if actor.kind === "user"}
  <span class="actor" data-kind="user" data-actor={actor.id || undefined} title="person{me ? ' (you)' : ''}: {actor.name}"><Icon name="person" size="sm" />{#if actor.id}<a class="nm" href={href.user(actor.id)}>{you && me ? "you" : actor.name}</a>{:else}<span class="nm">{you && me ? "you" : actor.name}</span>{/if}</span>
{:else if actor.kind === "agent"}
  <span class="actor" class:muted={removed} data-kind="agent" data-actor={actor.id || undefined} data-removed={removed || undefined} title={live?.template ? `agent template: ${live.template}` : removed ? "removed agent" : "agent"}><StatusDot kind={box} />{#if project && actor.id}<a class="nm" href={href.agent(project, actor.id)}>{actor.name}</a>{:else}<span class="nm">{actor.name}</span>{/if}</span>
{:else if actor.kind === "cli" && operator}
  <span class="actor" data-kind="cli" title="the operator, at the CLI"><Icon name="term" size="sm" /><span class="nm">operator</span></span>
{:else if actor.kind === "cli"}
  <span class="actor muted" data-kind="cli" title="the CLI: no person on the hub">-</span>
{:else if actor.kind === "hub"}
  <span class="actor muted" data-kind="hub" title="the hub">hub</span>
{:else}
  <span class="actor muted" data-kind="unknown" title="a user the hub no longer has"><Icon name="person" size="sm" /><span class="nm">{actorText(actor)}</span></span>
{/if}
