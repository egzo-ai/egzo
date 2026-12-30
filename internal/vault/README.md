# Vault backend tests

Fast Go tests (`go test ./internal/vault`) use fakes/fixtures and cover the shared backend contract plus each
backend's parsing and error classification. They never need a real password manager.

Real backends run separately from the platform specs matrix in a pytest suite under `specs/vaults`, driving the
built `egzo` binary with `egzo project check` on a tiny project:

```console
$ python3 -m venv specs/.venv
$ specs/.venv/bin/pip install -r specs/requirements.txt
$ make test-vaults                              # builds bin/egzo, both backends disabled -> skip
$ EGZO_VAULT_PASS=1 make test-vaults            # real pass fixture
$ EGZO_VAULT_VAULTWARDEN=1 make test-vaults     # local Vaultwarden + real bw fixture
```

`make test-vaults` runs `bin/egzo project check` with the real backend configured; it checks the reported states
(`set`, `empty`, `missing`, `unreadable`), global failures, real value lengths through the short-secret-key byte
count, and that no secret value leaks into output. Whole-text reads (`ReadSecretText`, such as an entire pass entry
for an SSH key) and exact field output cannot be observed through `project check`; their semantics stay covered by
the Go contract tests with fake CLIs. A disabled backend skips; an explicitly enabled backend with missing
prerequisites fails clearly. Tests never print secret values. The Python suite needs only `pytest`, PyYAML and
`openssl`; `specs/requirements.txt` has the Python packages.

## `pass` (`EGZO_VAULT_PASS=1`)

Requires `pass`, `gpg`, `gpgconf` and `gpg-agent`. The fixture creates its own temporary `PASSWORD_STORE_DIR`, a
throwaway `GNUPGHOME` and GPG key, seeds entries with real `pass insert`, and kills the test gpg-agent at the end.

## `vaultwarden` (`EGZO_VAULT_VAULTWARDEN=1`)

Requires the official Bitwarden CLI `bw` (tested with 2026.11.2), a usable Docker daemon and `openssl`. The fixture
starts a pinned real `vaultwarden/server` container on a random loopback port behind a temporary Python TLS reverse
proxy, registers a throwaway account, logs in with `bw`, seeds login/re-prompt/trash fixtures through real `bw`
commands (including a trashed item), syncs, and runs `egzo project check` against it. The container and data
directory are removed at the end. No Bitwarden cloud account or repository secret is used.

In CI, `.github/workflows/vaults.yml` runs `make test-vaults` separately from the specs platform matrix. The
`vaults (pass)` and `vaults (vaultwarden)` jobs need no repository secrets and run on pull requests and pushes to
`main`, unless only docs or the website changed. The Vaultwarden job installs the pinned `bw` binary and the fixture starts its
own pinned local Vaultwarden container, so no Bitwarden cloud account or secret is needed.
