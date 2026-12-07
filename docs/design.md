# Design: `cub secret`

**Status:** Milestones 1 and 2 (`cub secret list`, from ExternalSecrets and from
SecretProviderClasses) and `cub secret keys` implemented; the rest is a proposal
**Date:** 2026-11-26, revised 2026-12-07
**Related:** the bot `cub secret` talks to is secretsbot, which has its own repository and its
own design document.

## 1. What this is

ConfigHub stores no secret values, and that does not change. Configuration names its secrets
through resources that tell a cluster which keys of which store to fetch. Two mechanisms are in
common use. With the External Secrets Operator (ESO), an `ExternalSecret` says which keys of
which `SecretStore` become which Kubernetes Secret. With the Secrets Store CSI Driver, a
`SecretProviderClass` says which keys Pods mount as files. `cub secret` is defined over the keys,
whichever resource names them, and reads both.

People still think in secrets: which ones does this app need, does the key exist in prod, set it,
is anything still using it. `cub secret` answers in those terms. A secret is presented as an
entity, with list, get and set, and with the flags the entity commands have. No secret entity
exists on the server. The commands derive everything from two places:

- **ConfigHub**, always: the resources in Units that name secrets, read through the Resource
  entity. This says which secrets exist as far as configuration is concerned, and what uses them.
- **A secrets bot**, when one is available: a bot in the cluster, connected to a Channel, with
  credentials for the secret store. This says whether a key exists in the store, and it is the
  only path for setting or reading a value.

Every command works without a bot as far as it can. What needs a bot says so when none answers.

## 2. What a secret is

**A secret is a key in a secret store, as the configuration bound to one Target names it.**

- Its identity is the Target, the store reference (kind, namespace, name) and the key.
- A key that several resources read is one secret with several uses.
- The same key named under two Targets is two secrets. Each cluster reaches its own store with
  its own credentials, and the bot that can answer for one cannot answer for the other.
- Configuration bound to no Target (a base) is listed with an empty Target. Nothing can be
  checked or set for it; it shows what the variants will inherit.
- In an ExternalSecret, `data[].remoteRef` and `dataFrom[].extract` each name one key.
  `dataFrom[].find` names every key under a path and is listed as a rule. Entries that read a
  generator name no stored key and are left out.

**Stores.** When the SecretStore or ClusterSecretStore is held in ConfigHub, bound to the same
Target (or, for a base, in the same Space), its provider, service, region and key prefix are
shown, and the prefix is applied to the key. A store defined only in the cluster is shown by the
name the ExternalSecret references, marked unresolved; a bot can resolve it from the cluster.

**SecretProviderClasses.** A `SecretProviderClass` names keys of a store with no store
resource of its own: the store is the class's provider and parameters, plus the identity the
Pod runs as, so the account is implicit and the region often is. Its keys are listed with that
backend as the store: provider, service and region for `aws`, address and Vault namespace for
`vault`. The key list is a provider-specific document held inside a string, so each provider
has its own parser. `aws` and `vault` are read; a class of another provider is left out with a
note on stderr.

- An `aws` object is a Secrets Manager secret or a Parameter Store parameter, by `objectType`
  or by ARN. A `jmesPath` entry is a use of one property of it.
- A `vault` object is a `secretPath`, with `secretKey` as the property.
- A value copied into a Kubernetes Secret through `secretObjects` shows that Secret and key,
  as an ExternalSecret's use does.
- The driver fetches a class's keys only for a Pod that mounts the class. Each use therefore
  lists `MountedBy`: the resources bound to the same Target whose Pod template mounts the class
  by name in its namespace. They are found by a condition on the volume, so any kind with a Pod
  template is included.
- The same key named by an ExternalSecret and by a class is two entries, because nothing in
  ConfigHub says that a SecretStore and a class's backend are the same store.

The readers are built and tested against fixtures written from the providers' documented
formats. The bot side carries over unchanged, since status, set and reveal talk to the
store whichever mechanism delivers the value.

## 3. Commands

| Command | Needs a bot | Milestone |
|---|---|---|
| `cub secret list` | no; `--status` shows store status when one answers | 1 (SecretProviderClasses: 2, status: 3) |
| `cub secret keys` | yes | added 2026-12-07 |
| `cub secret get <key>` | no; same | 3 |
| `cub function vet secrets` | yes | 4 |
| `cub secret set <key>` | yes | 5 |
| `cub secret get <key> --reveal` | yes, and the bot must allow reading | 6 |

**Filters select the resources that name secrets.** `--space`, `--target`, `--namespace`, `--where` and
`--where-resource` mean what they mean on `cub k8s get`, applied to ExternalSecrets and
SecretProviderClasses; the secrets shown are the keys those name. `--where` takes resource fields and the `Unit.`,
`Space.` and `Target.` prefixes. This is the existing Resource query, so the server evaluates
it. A `--where` on fields of the secret itself (`Key`, `Status`) would need client-side
evaluation and is not proposed; `-o jq` covers it.

**Naming one secret.** `cub secret get` and `cub secret set` take the key, with `--target` and,
when a Target has the key in more than one store, `--store`. A key no resource names can
still be set, with `--target` and `--store` given.

## 4. Finding the bot

One secrets bot per Target is the assumed topology. Its Channel lives in the Target's Space,
the placement k8sbot uses.

A Channel has no Target field, so the rule is by convention: **the bot for a Target is the
Channel in the Target's Space that declares a `secrets.` command.** One match is the bot. No
match is "no bot". Several matches is an error that asks for `--channel`, which always overrides
the rule. Other topologies (one bot for several Targets, a bot per store) fit behind `--channel`
today and behind a different rule later.

**Degrading.** The status of a secret is one of `present`, `missing`, `unverified` (the bot
answered but could not check: store not found, provider not served, backend error) or blank
(nobody was asked). `cub secret list --status` asks each Target's bot once, in parallel, with
a short deadline. No Channel, a Channel nobody holds, a missing `Use` grant or a timeout leave
the status blank and print one line per Target on stderr saying which of those it was. The list
itself always prints. Without `--status` no bot is asked: asking creates a command run per
Target, which shows in the run list. `set` and `--reveal` fail with the same
explanation, since they have nothing to fall back to.

## 5. What the bot serves

secretsbot today declares one command, `secrets.check variant=<space>`, which checks a whole
Space and records an Attestation. It stays. Added:

- **`secrets.list`** (in secretsbot since v0.1.11). Returns the names of the keys the store
  holds, under the prefixes the bot's operator configured, and never a value. `cub secret keys`
  runs it and joins each key, by name, with the uses the Target's configuration makes of it. It
  is the first command here that asks a bot, and uses the discovery rule of §4 with
  `secrets.list` as the declared command.
- **`secrets.status`** (milestone 3). Takes a list of store references and keys, returns
  `present`, `missing` or `unverified` for each, with the store's metadata for the key (last
  changed, version) and never a value. The bot resolves each store from the cluster, and from the
  provider block `cub` sends along when ConfigHub holds the store.
- **`vet-secrets`** (milestone 4), a validating function served on the bot's Channel.
  It passes when every key the Unit's ExternalSecrets and SecretProviderClasses name is
  present, and reports each missing or unverified key as an issue. It runs by hand with
  `cub function vet secrets --channel <space>/secretsbot`, and from a Trigger that
  names the Channel, which makes unfulfilled secrets a validation error on the Unit with no
  ChangeWorkflow involved. A function receives one Unit; a SecretStore in a sibling Unit is read
  from the cluster or, before its first release, from ConfigHub as the bot's service account.
  secretsbot's design deferred this form on 2026-10-14 because functions on Channels had
  not shipped; they have now.
- **`secrets.set`** (milestone 5) and **`secrets.reveal`** (milestone 6), below.

## 6. Values

A command run's params and result are stored and listed, so a value never travels in one in the
clear.

**Set.** The bot publishes a public key in the `Attributes` of its `secrets.set` command. `cub`
encrypts the value to that key before creating the run; the bot decrypts in the cluster and
writes to the store. The run holds ciphertext only the bot's key opens. `cub secret set` reads
the value from stdin or a file, never from an argument. Create-only versus overwrite is enforced
in the store's own policy (`ssm:Overwrite`, `CreateSecret` versus `PutSecretValue`), with
`--overwrite` as the request. Who may set is a grant on the Channel: write commands are served on
a second Channel (`secretsbot-write`) so that `Use` can be granted separately from status.

**Reveal.** Off unless the bot is deployed with reading allowed and its store policy grants it.
`cub` generates a key pair per request and sends the public half; the bot returns the value
encrypted to it. The run holds ciphertext only that `cub` process can open. This ends
secretsbot's rule that it never reads a value, for deployments that opt in; the default bot
keeps the rule.

## 7. Milestones

1. **`cub secret list` from configuration.** Implemented with this document, reading
   ExternalSecrets. No bot.
2. **SecretProviderClasses.** Implemented: a second reader feeding the same list, for the `aws`
   and `vault` providers, with the workloads that mount each class. No bot.
3. **Status.** `secrets.status` in secretsbot; bot discovery, `--status` and degrading in
   `cub secret list`; `cub secret get`.
4. **Validation.** `vet-secrets` on the bot's Channel; a Trigger example.
5. **Set.** Sealed `secrets.set`, the write Channel, `cub secret set`.
6. **Reveal.** Opt-in `secrets.reveal`, `cub secret get --reveal`.
7. **More stores.** AWS Secrets Manager and Vault in secretsbot (Parameter Store only today).

Each milestone is usable without the next.

## 8. Open questions

1. **Channel to Target.** The convention in §4 works for one bot per Target. A `TargetID` on
   Channel would make it a fact.
2. **The scope flags.** The plugin carries its own implementation of the scopes of
   `cub k8s get`, since `cub` keeps that code in its command package. If the SDK comes to offer
   it, the plugin should use that.
3. **Sealing scheme.** HPKE (RFC 9180) with X25519 is the proposal; `age` is the alternative
   with an existing file format.

## 9. Decisions

- 2026-11-26: `cub secret list` shows one row per secret, with its uses folded into the row
  and listed in full in the serialized output. A row per use gives more visibility and more
  repetition, and few keys have more than one use. A per-use
  view can be added as an option if the folded column proves too little.
- 2026-11-26: `cub secret list` asks no bot unless given `--status`. The default can flip once
  status has been in use.
- 2026-11-26: ExternalSecrets only for now; the Secrets Store CSI Driver is noted in §2 as the
  next source and deferred until a user of it appears.
- 2026-11-28: clusters commonly run both mechanisms. Reading
  SecretProviderClasses moves to milestone 2, ahead of the bot work. The use record names its
  resource by `Resource` and `Kind`, and the validation function is `vet-secrets`.
- 2026-11-28: the `aws` and `vault` providers are read first. The use of a
  key named by a class is the class, parallel to an ExternalSecret, with the mounting workloads
  listed on it.
- 2026-12-04: `cub secret` is a `cub` plugin with a repository of its own, and was never
  released as part of `cub`. Most of it is knowledge of other projects' formats, which can then
  ship on its own schedule. The bot keeps its own repository; the set, reveal and status
  commands are a protocol between the two, which each side has to version. The cost is the scope flags and output formats,
  reimplemented here (§8). `-o custom-columns` and stored Filters are not offered.
- 2026-12-07: `cub secret keys` added ahead of milestone 3, once secretsbot served
  `secrets.list`. It lists the store's side, where `list` lists configuration's, and shows the
  keys nothing names. Keys are joined by name alone, which is right while a Target has one
  store; a Target with several stores needs the store in the join.
