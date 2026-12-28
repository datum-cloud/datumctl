---
title: "Plugin System Design"
sidebar:
  order: 6
---

# datumctl Plugin System

This document covers the architectural design for the datumctl plugin system.
It is intended as a reference for contributors building the plugin infrastructure
and for teams authoring first-party plugins.

---

## Goals

- Let domain teams (compute, networking, billing, audit) ship CLI extensions
  independently without modifying core `datumctl`.
- Establish a stable contract that survives datumctl version upgrades.
- Keep the security blast radius of a third-party plugin small.
- Give plugin authors a clear, low-friction path to ship.

---

## How plugins work

A plugin is any executable named `datumctl-<name>` that is either:

1. **Managed** — installed via `datumctl plugin install` into
   `~/.datumctl/plugins/` and recorded in `plugins.json`.
2. **Unmanaged** — placed on the user's `PATH` by any other means.

When a user runs `datumctl <name>`, datumctl resolves the command using this
precedence order:

1. **Built-in commands** — always win. A plugin named `datumctl-get` or
   `datumctl-login` will never shadow a built-in. `datumctl plugin install`
   rejects any plugin whose name collides with a built-in at install time.
2. **Managed plugins** — binaries in `~/.datumctl/plugins/`.
3. **Unmanaged plugins** — binaries named `datumctl-<name>` found on `PATH`.

If a matching plugin is found (steps 2–3), datumctl execs it, passing through
all remaining arguments.

Unmanaged plugins trigger a one-time warning:

```
warning: 'datumctl-compute' is not a managed plugin and has not been verified.
```

### Commands shown under another plugin's name

datumctl holds a short table of routes, each showing one plugin's command under
another command's name. Today there is one: `datumctl iam access-rule ...` runs
the `network` plugin's `access-rule ...`, so a project's issuers and the network
access rules that use them sit under one `datumctl iam`. Plugins can't declare
routes, so no plugin can take another's command.

- A route matches only the first word after its parent, once datumctl's own
  flags (`--project`, `--organization`, `--session`) are read; an unknown flag
  between them is left for the parent's plugin.
- It runs only the managed plugin, never one found on `PATH`, and says how to
  install it when it's missing, or to upgrade it when a route names a minimum
  version.
- `datumctl iam --help`, and a bare `datumctl iam`, end with an "Also under iam"
  list; completing the word after `iam` offers the routed commands too.
- `datumctl network access-rule ...` keeps working unchanged.

---

## Directory layout

```
~/.datumctl/
  config                       # CLI configuration
  credentials.json             # stored credentials
  plugins/                     # managed plugin binaries
  plugins/plugins.json         # install record (see below)
  plugins/plugin-index.json    # cached plugin index
```

datumctl searches `plugins/` before `PATH` so managed and unmanaged plugins
are always distinguishable.

---

## Installation

### From the curated index

The curated plugin index lives at
[datum-cloud/datumctl-plugins](https://github.com/datum-cloud/datumctl-plugins).
Plugins listed there can be installed by name:

```sh
datumctl plugin install compute
datumctl plugin install --all-available
datumctl plugin search
datumctl plugin search --index datum -o json
datumctl plugin list
datumctl plugin upgrade compute
datumctl plugin upgrade --all
datumctl plugin remove compute
```

`plugin install --all-available` installs every plugin in the official `datum`
catalog, or in the catalog named by `--index`. It upgrades plugins that are
behind the catalog, leaves up-to-date ones alone, and skips a plugin whose name
is already installed from another catalog or from GitHub rather than replace
it. It also skips deprecated plugins that aren't installed. A plugin that
fails is reported at the end without stopping the rest.
With a third-party catalog it first lists the plugins it would install and asks
to confirm; pass `--yes` to skip the prompt. Without a terminal and without
`--yes`, it exits with an error rather than install anything.

`plugin search -o json` prints an array of `{name, index, version, trust,
description}` objects, plus a `deprecated` object when the catalog marks the
plugin deprecated, and `-o name` prints one plugin name per line, for scripts
and agents.

`plugin upgrade` reinstalls a plugin from the catalog or GitHub repository it
was installed from, skipping any plugin already at its latest version. With
`--all`, every installed plugin is upgraded; a plugin that fails is reported
at the end without stopping the rest.

The index is cached locally at `~/.datumctl/plugins/plugin-index.json`
and refreshed automatically when stale (default TTL: 1 hour). Override the
index URL with `DATUMCTL_PLUGIN_INDEX_URL` for testing.

### From a GitHub Release

Any plugin can be installed directly from a GitHub Release without being listed
in the curated index:

```sh
datumctl plugin install datum-cloud/datumctl-compute          # latest release
datumctl plugin install datum-cloud/datumctl-compute@v1.2.0   # specific version
```

This path requires a `checksums.txt` file alongside the release archives in
goreleaser's default two-column format.

### Restoring all plugins

Running `datumctl plugin install` with no arguments restores all plugins
recorded in `plugins.json` — useful for reproducing a plugin set on a new
machine.

---

## Deprecating a catalog plugin

A plugin can move from one catalog to another, for example when a plugin
built for the Milo platform moves from the Datum Cloud catalog to
`milo-os/cli-plugins`. Removing the old entry right away would break
`plugin upgrade` for everyone who installed from it, so the old entry first
marks itself deprecated and names its replacement:

```yaml
spec:
  # ...version, platforms, and other fields as before
  deprecated:
    message: ipam moved to the Milo catalog.
    replacement:
      catalog: milo-os/cli-plugins   # a catalog source, as `plugin index add` takes
      name: ipam                     # optional; defaults to this plugin's name
```

- `replacement.catalog` is a catalog source, not a catalog name. Users choose
  their own names when they add a catalog, so datumctl recognizes the
  replacement's catalog by resolving both sources and comparing them. For
  example, `milo-os/cli-plugins`, `github.com/milo-os/cli-plugins`, and
  `https://raw.githubusercontent.com/milo-os/cli-plugins/main/index.yaml` are
  the same catalog. GitHub sources match by owner and repository regardless of
  case or branch.
- `plugin index validate` reports a `deprecated` block that has no `message`
  or no `replacement.catalog`.
- The field is additive. datumctl parses catalogs without rejecting unknown
  fields, so releases that predate deprecation support keep installing and
  upgrading a deprecated plugin as usual.

A deprecated entry stays in its catalog and keeps receiving releases until its
catalog removes it, so installs and upgrades keep working during the
deprecation period.

### What users see

`plugin install`, `plugin install` with no arguments (restore), and
`plugin upgrade` print a notice to stderr for a deprecated plugin.
`plugin upgrade` prints it whether the plugin was upgraded or was already up
to date. For the entry above, a user whose registry doesn't have the
replacement's catalog sees:

```text
warning: ipam is deprecated: ipam moved to the Milo catalog.
  To switch to the replacement:
    datumctl plugin index add milo-os milo-os/cli-plugins
    datumctl plugin install milo-os/ipam
```

If the replacement's catalog is already registered, the notice shows only the
`plugin install` line. When an allow-list disables that catalog, the notice
says the catalog is disabled and prints no commands. Installs and upgrades
still proceed. Plugins installed directly from GitHub have no catalog entry and
get no notice.

When both a deprecated plugin and a replacement with the same name are
available, a bare-name install such as `datumctl plugin install ipam` picks the
replacement instead of reporting that the name exists in multiple catalogs. If
other catalogs also have a plugin with that name, the collision error lists
only those and the replacement. A replacement with a new name isn't picked
this way; install it with `datumctl plugin install <catalog>/<new-name>`.
When the install proceeds from the replacement, it first prints
`note: <name> in <catalog> is deprecated; installing its replacement from <catalog>`
to stderr, once per deprecated match it dropped.

`plugin install --all-available` skips a deprecated plugin that isn't
installed and prints `Skipped <name>: deprecated`. It still upgrades a
deprecated plugin that is already installed and prints the notice.

To move, run `datumctl plugin install <catalog>/<name>`. The plugin is then
recorded as installed from the new catalog, so `plugin upgrade` uses that
catalog and the notice stops.

Listings show deprecation too. `plugin list` reads only cached catalog indexes,
shows `deprecated` in the STATUS column (it replaces `update` but not `!` or
`?`; the upgrade hint still prints when a newer version exists), and prints the
notice for each deprecated plugin to stderr after the table, whatever its
STATUS. `plugin search` prefixes the description with `[deprecated]` and, in
table output, prints the notice for each deprecated result to stderr after the
table. With `-o json`, the result carries the catalog's `deprecated` object;
`-o json` and `-o name` print no notice. `plugin browse`
adds `(deprecated)` after the plugin name and appends the notice to the details
pane.

---

## plugins.json schema

`plugins.json` records every managed install. It is the source of truth for
`plugin list`, `plugin upgrade`, and `plugin remove`.

```json
{
  "plugins": {
    "compute": {
      "source": "compute",
      "version": "v0.8.0",
      "sha256": "abc123...",
      "installed_at": "2026-05-26T00:00:00Z",
      "manifest": {
        "name": "compute",
        "version": "v0.8.0",
        "description": "Deploy and manage containerized workloads on Datum Cloud",
        "api_version": 1
      }
    }
  }
}
```

`source` is either the short index name (e.g. `compute`) or a
`github.com/owner/repo` path for direct GitHub installs.

---

## Plugin manifest

Every plugin binary must respond to `--plugin-manifest` with a JSON document
on stdout:

```json
{
  "name": "compute",
  "version": "v0.8.0",
  "description": "Deploy and manage containerized workloads on Datum Cloud",
  "min_datumctl_version": "v0.10.0",
  "api_version": 1,
  "min_api_version": 1
}
```

datumctl reads this manifest at install time to validate compatibility. If a
plugin does not respond to `--plugin-manifest`, datumctl treats it as
unversioned and skips compatibility checks.

---

## Context passthrough

datumctl sets the following environment variables before execing a plugin:

| Variable                   | Value                                              |
|----------------------------|----------------------------------------------------|
| `DATUM_ORG`                | Current organization slug                          |
| `DATUM_PROJECT`            | Current project slug (may be empty)                |
| `DATUM_API_HOST`           | API base URL (e.g. `api.datum.net`)                |
| `DATUM_PLUGIN_API_VERSION` | Integer API version (currently `1`)                |
| `DATUM_CREDENTIALS_HELPER` | Absolute path to the datumctl binary               |
| `DATUM_SESSION`            | Active session name (may be empty)                 |

**Tokens are not passed as environment variables.** Plugins fetch a token on
demand via the credentials helper:

```sh
$DATUM_CREDENTIALS_HELPER auth get-token --session $DATUM_SESSION
```

Omit `--session` when `DATUM_SESSION` is empty. The Go SDK's `plugin.Token()`
handles this automatically.

### Why not `DATUM_TOKEN`?

Passing a raw token in an environment variable freezes the auth mechanism —
every plugin that reads `DATUM_TOKEN` directly must be updated if tokens become
shorter-lived, audience-scoped, or replaced by a different credential type.
The credentials helper insulates plugins from these changes entirely.

---

## `DATUM_PLUGIN_API_VERSION`

This integer increments only when the plugin contract (env var names, manifest
schema, credentials helper interface) changes in a breaking way. Plugin authors
check this value if they need to handle multiple datumctl generations. It is
independent of datumctl's own semver version.

Current version: **1**

---

## Go SDK

First-party and community plugins written in Go should use:

```
go.datum.net/datumctl/plugin
```

The SDK provides:

- `plugin.Context()` — reads all `DATUM_*` env vars into a typed struct.
- `plugin.Token()` — calls the credentials helper and returns a token string.
- `plugin.UserAgent(name, version)` — returns the `User-Agent` to send on every
  API request: `datumctl-<name>/<version> (<os>/<arch>)`.
- `plugin.NewRootCmd(name, short)` — returns a pre-configured `*cobra.Command`
  with `--org`, `--project`, and `--output` flags wired to the injected context.
- `plugin.ServeManifest(m)` — handles `--plugin-manifest` and exits before
  Cobra runs.

See `examples/plugin-dns/` for a working reference implementation.

Send that `User-Agent` on every Datum Cloud API request. The activity log
labels each change with the client that made it from this header alone, and
recognizes `datumctl-<name>` as a datumctl plugin, so a request without it
shows up as an unknown client:

```go
req.Header.Set("User-Agent", plugin.UserAgent(m.Name, m.Version))
```

Plugins written in other languages can implement the same contract manually —
the protocol is just environment variables and a subprocess call. They should
send the same `datumctl-<name>/<version> (<os>/<arch>)` User-Agent.

---

## Security model

| Plugin type | Token access | Verification |
|-------------|--------------|--------------|
| Managed (index) | On demand via helper | SHA256 verified against index manifest |
| Managed (GitHub) | On demand via helper | SHA256 verified against `checksums.txt` |
| Unmanaged | On demand via helper | None — user warning shown |

Because tokens are fetched on demand rather than injected at startup, a plugin
process that exfiltrates its environment variables does not automatically
capture a usable credential. A determined attacker can still call the helper,
but this raises the bar meaningfully over raw env var injection.

Future: audience-scoped tokens (e.g., `datumctl auth get-token
--audience=dns.datum.net`) will let datumctl issue tokens that are only valid
for a specific plugin's API surface.

---

## Compatibility and versioning

Plugin authors declare a minimum datumctl version in their manifest. datumctl
validates this at install time and warns (but does not block) at invocation if
the running version is below the declared minimum.

datumctl guarantees that `DATUM_PLUGIN_API_VERSION=1` env vars and the
credentials helper interface are stable for the lifetime of API version 1.
Breaking changes increment the version and are announced in release notes with
a migration guide.

---

## V1 scope

| Component | Status |
|-----------|--------|
| PATH shim (`datumctl <name>`) | V1 |
| Managed install dir + `plugins.json` | V1 |
| `datumctl plugin install/list/upgrade/remove` | V1 |
| Curated plugin index (`datum-cloud/datumctl-plugins`) | V1 |
| Direct GitHub Release install (`owner/repo[@version]`) | V1 |
| ENV context passthrough | V1 |
| Credentials helper (`datumctl auth get-token`) | V1 |
| Plugin manifest (`--plugin-manifest`) | V1 |
| Go SDK (`go.datum.net/datumctl/plugin`) | V1 |
| Reference first-party plugin (`compute`) | V1 |
| TUI panel extension points | V2 |
| MCP tool registration | V2 |
| `datumctl plugin new` scaffolding | V2 |
| Audience-scoped tokens | V2 |
