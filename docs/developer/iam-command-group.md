# The `datumctl iam` command group

**Status:** proposed. **Applies to:** `datumctl` and the plugins that add commands under `iam`.

## Summary

`datumctl iam` is where a customer manages who their workloads are and what those workloads may reach. Two plugins supply its commands:

| Command | Supplied by | Manages |
|---|---|---|
| `datumctl iam issuer` | the `iam` plugin, from [milo-os/identity](https://github.com/milo-os/identity) | Workload identity issuers: whose tokens a project trusts |
| `datumctl iam access-rule` | the `network` plugin, from [network-services-operator](https://github.com/datum-cloud/network-services-operator) | Network access rules: which of an issuer's tokens may join a network |

`datumctl` runs one plugin per command name, so it holds one route: `datumctl iam access-rule ...` runs the `network`
plugin's `access-rule ...`. Each plugin keeps its own repository and releases, and `datumctl network access-rule ...`
works as well.

## Why one group

Letting a workload use Datum with the token its own platform issues takes two steps: trust the issuer, then say which of
its tokens may reach what. A customer does both as one task, so both commands belong in one place, whichever team owns
the code.

```sh
datumctl iam issuer create prod-cluster --issuer-url https://oidc.example.com/clusters/prod
datumctl iam access-rule create billing --issuer prod-cluster --network payments \
  --claim /sub=system:serviceaccount:billing:worker
```

The rule's owner decides who may reach its target, so a rule lives with that service: network-services-operator owns
the network access rule, and Connect judges it. The issuer stays the identity service's, which knows nothing about
networks.

## How the route works

**The table is `datumctl`'s.** Routes are fixed in `datumctl`'s code, as the `ai` alias for the `assistant` plugin is.
No plugin can declare one, so no plugin can take a command another plugin has.

**It matches the first word after the parent.** `datumctl` reads its own flags (`--project`, `--organization`)
before and after `iam`, and `--session` anywhere, then routes only when the next word is `access-rule`. Flags after
`access-rule` go to the `network` plugin, except `--session`:

| Typed | Runs |
|---|---|
| `datumctl iam access-rule list` | `network access-rule list` |
| `datumctl --project p iam access-rule list` or `datumctl iam --project p access-rule list` | `network access-rule list`, in project `p` |
| `datumctl iam issuer create access-rule ...` | `iam issuer create access-rule ...`: an issuer with that name |
| `datumctl iam -o json access-rule list` | `iam ...`: `datumctl` can't tell whether an unknown flag takes a value, so it doesn't route |

**It fails closed.** Once a line matches the route, it runs only the `network` plugin installed through `datumctl`, after
the same integrity check as any managed plugin, never a binary found on `PATH`. Any failure after the match ends the
command with its own error; it never falls back to running `iam`. Without the plugin, the error says how to install it.

**A minimum version.** The route names the oldest `network` release that has the commands, v0.48.0. An older plugin is
refused with an instruction to upgrade, going by the version its binary reported when it was installed. A development
build, whose version isn't a release, is let through.

**Help and completion match running.** `datumctl iam --help`, and a bare `datumctl iam`, end with:

```text
Also under iam:
  access-rule   Let an issuer's tokens join a network (from the network plugin)
```

`datumctl iam access-rule --help` and completion of its verbs come from the `network` plugin, and completing the word
after `iam` offers `access-rule`. The route works even when the `iam` plugin isn't installed.

## What it doesn't do

- **No general mechanism.** A second shared command needs a `datumctl` release that adds it to the table. There is one
  today.
- **No change to plugins.** Neither plugin's manifest changes, and plugins built against older SDKs keep working.
- **No judging.** The commands under `iam` report what the owning service decided; `datumctl` adds nothing to it.

## Adding a route

A route belongs in the table only when a customer meets the command as part of a task another plugin's group already
covers, and the owning service agrees. Each route names its parent, its command, its plugin, a one-line description for
help, and the minimum plugin release that has the command.
