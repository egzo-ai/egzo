# Keeping the provider list current

egzo knows model providers by hand, in two places:

| what | where |
|---|---|
| the types: hosts, paths, variable, headers | `internal/config/providers.go` |
| the first-project page: labels, order, the model it writes for OpenCode's two types | `hub/web/src/lib/firstproject.ts` |

The types decide where a key may go, so they are never fetched or generated. egzo has no list of models: `model:` goes to the harness as
written, and the harness knows its models. The two on the page are the only ones egzo picks.

## The check

```sh
make check-providers
```

It takes what the page writes for every harness and provider and compares it with [models.dev](https://models.dev), whose catalog OpenCode
uses, and with the package of the pi version egzo pins. It needs the network and no key. The `providers` workflow runs it every Monday, and on
a pull request that changes one of the files above or pi's version.

It fails when a provider is gone, a harness reads another variable or calls an address the key may not go to, the page's model is gone,
deprecated or has no tools, or OpenCode has no free model left. It also lists models newer than the page's, of the same family, which is not a
failure.

It cannot see:

- which header a key goes in, and the variables of Claude Code and Codex;
- sign-ins ([OAuth sign-ins](../../docs/reference/oauth.md));
- whether a key works: nothing here has one.

## When it fails

1. **The page's model:** pick another in `defaultModel` (`firstproject.ts`): one with tools that pi has too. The two OpenCode types do not have
   the same models. Then `cd hub/web && npx vitest run -u src/lib/firstproject.test.ts` rewrites the list the tests use.
2. **A variable or an address:** find the change at the provider or in the harness's source before touching the type. A new host is a new place
   a key may go: check that it is the provider's.
3. **A provider that is gone:** remove it as below. A file that names it is then refused, so say so in the release notes.
4. Run the check again, then grep `docs/` for the old model or host.

## Adding or removing a type

Add one when somebody asks for it, or when it is popular enough that they will. Anything else works
[without a type](../../docs/providers.md#a-provider-of-your-own).

1. `internal/config/providers.go`: the id is the one in models.dev, with `pi` when pi calls it something else (`-` when pi does not have it).
   Take the header from the harness's source, or from a request to a local server.
2. `hub/web/src/lib/firstproject.ts`: its label and variable. Then `npx vitest run -u` as above.
3. The table in [Model providers](../../docs/providers.md#types).
4. `make check-providers`, and the tests: they fail when the page or the table in the docs misses a type.
