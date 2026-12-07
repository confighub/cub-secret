# cub-secret

`cub secret`, a plugin for `cub`, the [ConfigHub](https://confighub.com) CLI. It presents the
secrets that configuration names as if they were entities.

ConfigHub has no secret entity and stores no secret values. Configuration names its secrets
through resources that tell a cluster which keys of which store to fetch. `cub secret` reads
those resources from Units and lists each key: the store it is read from, the Target whose
cluster reads it, and what uses it. It needs no cluster or cloud access.

```
cub plugin install confighub/cub-secret

cub secret list                                    # every secret the organization names
cub secret list --target prod/prod-cluster         # what one cluster has to be able to read
cub secret list --space my-app-prod -o wide        # with the backend and the Units
cub secret list -o jq='.[] | select(.Key == "/my-app/prod/api-token") | .UsedBy'
```

```
KEY                         STORE                                   TARGET               USED BY
/my-app/prod/api-token      SecretStore/my-app/aws-ssm              prod/prod-cluster    my-app/my-app-secrets
my-app/database             aws SecretsManager us-east-2            prod/prod-cluster    my-app/my-app-aws
secret/data/my-app/queue    vault https://vault.example.com:8200    prod/prod-cluster    my-app/my-app-vault
```

## What is read

- External Secrets Operator `ExternalSecret` and `ClusterExternalSecret`. When the
  `SecretStore` or `ClusterSecretStore` is held in ConfigHub, bound to the same Target, its
  backend is shown and its key prefix applied.
- Secrets Store CSI Driver `SecretProviderClass`, for the `aws` and `vault` providers. The
  class's own provider and parameters are shown as the store, and each use lists the workloads
  that mount the class. A class of another provider is left out, with a note on stderr.

A key that several resources read is one row. The same key named under two Targets is two rows,
since each cluster reaches its own store.

`cub secret list` reads configuration only: it shows no values, and it does not say whether a
key exists in its store.

## What the store holds

`cub secret keys` shows the other side: the keys a cluster's store holds, and what uses each.
ConfigHub cannot see into a store, so the answer comes from secretsbot, a bot running in the
cluster. The command runs the bot's `secrets.list` on its Channel, which takes `Use` on the
Channel, and puts beside each key the resources that name it in the configuration released to
the Target.

```
cub secret keys --target prod/prod-cluster                     # what the store holds
cub secret keys --target prod/prod-cluster --prefix /my-app    # under one prefix
cub secret keys --target prod/prod-cluster -o jq='.[] | select(.UsedBy | length == 0) | .Key'
```

```
44 keys in aws ParameterStore us-east-2 under /
KEY                          USED BY
/my-app/prod/api-token       my-app/my-app-secrets
/my-app/prod/old-token       -
```

A key shown with `-` is in the store and named by no ExternalSecret or SecretProviderClass on
that Target. Something outside ConfigHub may still use it. The bot returns names and never a
value, and lists only under the prefixes its operator allows. The bot is found as the Channel in
the Target's Space that declares `secrets.list`; `--channel space/channel` names another. `-o`
takes `wide`, `name`, `json` or `jq=<expression>`.

Whether each key that configuration names exists, and setting a value, are planned (see
[docs/design.md](docs/design.md)).

## Scopes and output

The scopes are those of `cub k8s get`, all ANDed. They select the resources that name secrets.

| Flag | Selects |
|---|---|
| `--space`, `--target` | where the resources live |
| `--namespace` | their Kubernetes namespace |
| `--where` | a condition on a resource or the entities containing it: `Unit.Slug`, `Space.Labels.Environment`, `Target.Slug` |
| `--where-resource` | a condition on a resource's configuration, e.g. `spec.provider = 'vault'` |

`-o` takes `wide`, `name`, `json`, `yaml` or `jq=<expression>`. `cub secret list --help`
describes the json record.

## Development

```
make check           # vet and unit tests, offline
make plugin          # install into cub from this checkout
```

`scripts/test-e2e.sh` tests the plugin end to end. It creates Spaces, so it runs only against a
local ConfigHub server. A `v*` tag makes a release.

## License

MIT. See [LICENSE](LICENSE).
