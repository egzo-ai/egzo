# Vault backend tests

Fast Go tests (`go test ./internal/vault`) use fakes/fixtures and cover the shared backend contract plus each
backend's parsing and error classification. They never need a real password manager.

Real backends run separately from the platform specs matrix:

```console
$ make test-vaults
$ EGZO_VAULT_PASS=1 make test-vaults
$ EGZO_VAULT_PROTON_PASS=1 EGZO_PROTON_PASS_SHARE_ID='<88-character share id ending in ==>' make test-vaults
```

A disabled backend skips; an explicitly enabled backend with missing prerequisites fails clearly. Tests never print
secret values.

## `pass` (`EGZO_VAULT_PASS=1`)

Requires `pass`, `gpg`, `gpgconf` and `gpg-agent`. The fixture creates its own temporary `PASSWORD_STORE_DIR`, a
throwaway `GNUPGHOME` and GPG key, seeds entries with real `pass insert`, and kills the test gpg-agent at the end.

## `proton-pass` (`EGZO_VAULT_PROTON_PASS=1`)

Requires `pass-cli` 2.8.0 or later on `PATH`, a logged-in `pass-cli` session (a viewer-scoped PAT is recommended;
run `pass-cli login` once per job with the PAT in the environment), and `EGZO_PROTON_PASS_SHARE_ID` naming the
dedicated test vault. Because a viewer PAT cannot seed items, the following read-only fixtures are pre-created once
in that vault (never commit real credentials; these are test values):

- Login item titled `egzo-vault-fixture`:
  - username `egzo-fixture-user`, password `egzo-fixture-password`;
  - note with two lines (the test checks it contains a newline);
  - custom text field `fixture_secret` = `egzo-fixture-custom`;
  - custom hidden/text field `fixture_empty` left empty;
  - custom section `Section` with field `secret` = `egzo-fixture-section`;
  - a TOTP field set to `otpauth://totp/Egzo:fixture?secret=JBSWY3DPEHPK3PXP&issuer=Egzo`.
- SSH key item titled `egzo-vault-ssh` holding any unencrypted OpenSSH private key.

In CI the Proton Pass token and Share ID come from repository secrets/variables on trusted refs only; never commit
them. The job sets a temporary `PROTON_PASS_SESSION_DIR` (mode 0700) and `PROTON_PASS_KEY_PROVIDER=fs`.
