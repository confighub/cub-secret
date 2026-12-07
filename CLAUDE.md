# cub-secret

Public repo (github.com/confighub/cub-secret, MIT): the `cub secret` plugin. It lists the
secrets that configuration in ConfigHub names, derived from ExternalSecrets and
SecretProviderClasses in Units. Read `README.md` for what it does and `docs/design.md` for the
definition of a secret, the commands planned with secretsbot, and the decisions made so far.

Flat `package main`, one concern per file: `main.go` (plugin manifest, root command),
`list.go` (flags and output), `keys.go` (`cub secret keys`: runs secretsbot's `secrets.list`), `query.go` (the ConfigHub queries), `inventory.go` (grouping uses
into secrets, and the ExternalSecret reader), `csi.go` (the SecretProviderClass reader).

- The plugin reads configuration through the ConfigHub API, and `keys` runs a bot command for
  key names. It never reads a secret
  value, and no command may put one in a command run's params or result. Setting and revealing
  values are designed as sealed exchanges with a bot; read the design before adding either.
- The scope flags mean what they mean on `cub k8s get`. Keep them that way; this is a second
  implementation of that query code, since `cub` keeps its own in its command package.
- A resource the readers cannot parse contributes nothing and the rest are still listed. A
  whole class of resources left out (an unread provider) gets a note on stderr.
- The json output is an interface. Add fields; do not rename or remove them.
- No command that `cub` has built in: `cub` refuses to install a plugin that claims one.
- Nothing internal: no hostnames, account IDs, customer names, or references to private
  repositories, issues or documents.

Loop: `make check` is offline; `make plugin` installs the working tree into cub;
`scripts/test-e2e.sh` needs a local ConfigHub server; a `v*` tag makes a release.
