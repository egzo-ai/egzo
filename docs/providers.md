# Model providers

An agent needs an account at a model provider: a subscription, or an API key. `providers:` lists those accounts, and each agent names the one
it uses. The agent never holds the key or the sign-in's tokens: it gets a [stand-in](security.md#how-secret-injection-works), which the proxy
swaps for the real one on the way to that provider.

```yaml
providers:
  claude: { type: anthropic, credential: { method: oauth } }     # a Claude subscription: sign in from the first agent
  go: { type: opencode-go, credential: env/OPENCODE_API_KEY }    # an OpenCode Go subscription, by its key

egress:
  default:
    allow: [models.opencode.ai]     # OpenCode's list of models; the providers' own hosts need nothing here

agents:
  architect: { harness: claude-code, provider: claude }
  coder: { harness: opencode, provider: go, model: glm-5.4 }
```

- **An entry is one account.** Its name (`claude`, `go`) is yours. Two accounts at one provider are two entries of the same `type`.
- **`type`** is the provider, by its id in OpenCode and [models.dev](https://models.dev). It says which hosts the key may go to, in which
  headers, and which variable the harness reads. [The list](#types) is below; a provider that is not in it [can be written out](#a-provider-of-your-own).
- **`credential`** is a secret, `<vault>/<secret>` ([vaults](project-file.md#vaults-and-secrets)), or a [method](#credentials).
- **An agent template has one provider**, whatever its harness. For two providers or two models, make two templates.
- **`model:` is the model's id at that provider**, without a prefix. egzo adds the one the harness wants: `glm-5.4` above is
  `opencode-go/glm-5.4` to OpenCode. An id that contains a slash is written whole (`model: anthropic/claude-sonnet-5` with `type: openrouter`).
- **The provider's hosts are reachable** by the agents that use it, on top of their [egress profile](sandboxing.md), and only by them. Nothing
  goes in the profile for it, except the few hosts a harness calls without a key ([below](#hosts-to-allow)).
- A provider and a [service](sandboxing.md#your-own-services) of an egress profile cannot have the same name.

Without `provider:`, egzo connects the harness to nothing: the agent has what its egress profile gives it.

## Examples

Two subscriptions at one provider, one for each template:

```yaml
providers:
  go-work: { type: opencode-go, credential: env/GO_WORK_KEY }
  go-home: { type: opencode-go, credential: env/GO_HOME_KEY }

agents:
  work: { harness: opencode, provider: go-work, model: glm-5.4 }
  home: { harness: opencode, provider: go-home, model: glm-5.4 }
```

One account for several harnesses, here OpenCode Go in Claude Code and in Codex too:

```yaml
providers:
  go: { type: opencode-go, credential: env/OPENCODE_API_KEY }

agents:
  claude: { harness: claude-code, provider: go, model: glm-5.4 }
  codex: { harness: codex, provider: go, model: glm-5.4 }
```

An API key where a subscription would do, billed per use:

```yaml
providers:
  anthropic: { type: anthropic, credential: main/anthropic/api-key }
  openai: { type: openai, credential: main/openai/api-key }
```

## Types

| type | the key goes to | variable |
|---|---|---|
| `anthropic` | `api.anthropic.com` | `ANTHROPIC_API_KEY` |
| `openai` | `api.openai.com` | `OPENAI_API_KEY` |
| `opencode-go` | `opencode.ai`, the subscription's paths | `OPENCODE_API_KEY` |
| `opencode` | `opencode.ai`, the model calls (pay as you go) | `OPENCODE_API_KEY` |
| `openrouter` | `openrouter.ai` | `OPENROUTER_API_KEY` |
| `google` | `generativelanguage.googleapis.com` | `GEMINI_API_KEY` |
| `xai` | `api.x.ai` | `XAI_API_KEY` |
| `groq` | `api.groq.com` | `GROQ_API_KEY` |
| `mistral` | `api.mistral.ai` | `MISTRAL_API_KEY` |
| `deepseek` | `api.deepseek.com` | `DEEPSEEK_API_KEY` |
| `cerebras` | `api.cerebras.ai` | `CEREBRAS_API_KEY` |
| `togetherai` | `api.together.ai` | `TOGETHER_API_KEY` |
| `moonshotai` | `api.moonshot.ai` | `MOONSHOT_API_KEY` |
| `fireworks-ai` | `api.fireworks.ai` | `FIREWORKS_API_KEY` |
| `zai-coding-plan` | `api.z.ai`, the subscription's paths | `ZHIPU_API_KEY` (`ZAI_API_KEY` in pi) |
| `zai` | `api.z.ai`, the pay-as-you-go paths | `ZHIPU_API_KEY` |

The list is best effort: which variable OpenCode and pi read and where they send the key was checked for each type, but not with an account
at each provider. If one does not work, [say so](https://github.com/egzo-ai/egzo/issues); meanwhile you can write it out.

Which harness takes which:

| harness | types |
|---|---|
| `claude-code` | `anthropic`, `opencode-go`, `opencode` |
| `codex` | `openai`, `opencode-go`, `opencode` |
| `opencode` | all |
| `pi` | all but `zai` |
| `custom` | all: the agent gets the variable, and your program does the rest |

**`opencode-go` and `opencode` need a `model:`** (except with the `custom` harness). One key opens both, and a harness left to choose picks a
model that is billed per use. The type `opencode-go` keeps the key on the subscription's addresses.

## Credentials

| credential | with | what it is |
|---|---|---|
| `env/NAME`, `main/some/key` | every type | an API key, from a [vault](project-file.md#vaults-and-secrets) |
| `{ method: oauth }` | `anthropic` with Claude Code, `openai` with Codex | a Claude or ChatGPT subscription, signed in from an agent ([how](sandboxing.md#oauth-services)): nothing in a vault |
| `{ method: setup-token, secret: env/CLAUDE_TOKEN }` | `anthropic` with Claude Code | the token `claude setup-token` prints, for a subscription with nobody there to sign in |

A `custom` agent may use any of them. An Anthropic key given as a setup token, or the reverse, is refused at `egzo project up`.

## Hosts to allow

Some harnesses call a host without a key. It goes in `allow` of the [egress profile](sandboxing.md):

| harness | host |
|---|---|
| `claude-code` with an API key or a setup token | `platform.claude.com` |
| `opencode` | `models.opencode.ai`, the list of models |

## A provider of your own

For a provider that has no type, a gateway or a server of your company's, leave `type` out and say where the key goes:

```yaml
providers:
  gateway:
    hosts: [llm.example.com]
    paths: [/v1/]                  # optional: the key goes nowhere else on the host
    env: GATEWAY_KEY               # the variable that holds the agent's stand-in
    headers: [Authorization]       # where the harness sends it
    credential: env/GATEWAY_KEY
```

That is what egzo enforces. Telling the harness about the server is the template's, in the harness's own [settings](harnesses.md#settings), so
`model:` goes to the harness as you write it. `egzo project check` warns when nothing tells Claude Code or Codex where the server is.

OpenCode:

```yaml
agents:
  coder:
    harness: opencode
    provider: gateway
    model: gateway/my-model
    settings:
      providers:
        gateway:
          name: Gateway
          package: "@ai-sdk/openai-compatible"
          env: [GATEWAY_KEY]
          settings: { baseURL: "https://llm.example.com/v1" }
          models: { my-model: {} }
```

Codex:

```yaml
agents:
  coder:
    harness: codex
    provider: gateway
    model: my-model
    settings:
      model_provider: gateway
      model_providers:
        gateway: { name: Gateway, base_url: "https://llm.example.com/v1", env_key: GATEWAY_KEY, wire_api: responses }
```

Claude Code, with a server that speaks Anthropic's API and `env: ANTHROPIC_AUTH_TOKEN` in the provider:

```yaml
agents:
  coder:
    harness: claude-code
    provider: gateway
    model: my-model
    env: { ANTHROPIC_BASE_URL: "https://llm.example.com" }
```

pi reads its servers from `~/.pi/agent/models.json`, which egzo does not write: ship it in your [image](images.md), with
`"apiKey": "$GATEWAY_KEY"`.

A server at a private address also needs its name in `proxy.upstream.private_hosts` ([sandboxing](sandboxing.md)).
