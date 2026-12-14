---
name: datumctl
description: >
  Lightweight routing skill for direct `datumctl` usage. Use when an agent
  needs to run Datum Cloud CLI commands, understand the authentication and
  context model, or decide whether to use the broader `datum-cloud/skills`
  repository or `datum-mcp` instead.
metadata:
  homepage: https://github.com/datum-cloud/datumctl
  source: https://github.com/datum-cloud/datumctl
---

# Datumctl

Use this skill when the task is specifically about running `datumctl`
commands directly.

## Choose the right integration

- For direct CLI execution, use `datumctl`.
- For a broader set of Datum-focused skills and agent installation targets, use
  `datum-cloud/skills`.
- For tool-based integrations in MCP-capable environments, use `datum-mcp`.

## Datumctl-specific rules

- Authenticate with `datumctl login` for interactive use.
- For headless or automation workflows, prefer machine-account authentication
  via `datumctl login --credentials <file>`.
- Most resource commands need either an active context or explicit
  `--organization` / `--project` flags.
- Prefer `-o json` or `-o yaml` when another tool or agent needs structured
  output.
- A person with no organization: run `datumctl invitations` first and ask
  whether to join one (`datumctl invitations accept <org>`) before creating.
- `datumctl create organization` sets up a new organization. Before a
  person's first organization it needs `--accept-terms`: show the person
  Datum's Terms of Service and Privacy Policy and ask before passing it.
  If the account is under review or suspended, tell the person and stop.
- If create organization warns it couldn't record the organization's
  agreement, run the `datumctl terms accept --organization <org>
  --accept-terms` command it prints. The person has already agreed.

## Safe starting points

```bash
datumctl version
datumctl login
datumctl get organizations
datumctl ctx
datumctl whoami
```
