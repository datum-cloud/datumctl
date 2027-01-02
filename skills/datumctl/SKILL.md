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
  If the person hasn't acknowledged Datum's Privacy Policy
  (https://datum.net/privacy-policy), joining stops and prints a sentence about
  it. Show them that sentence and ask, then run it again with `--accept-terms`.
  When joining, the flag covers only the Privacy Policy, not the Terms.
- `datumctl create organization` sets up a new organization. It needs
  `--accept-terms` every time, not only for a person's first organization.
  The flag says the person agrees to Datum's Terms of Service
  (https://datum.net/terms-of-service) for that organization and acknowledges
  its Privacy Policy (https://datum.net/privacy-policy), and that they get
  periodic emails with updates. Show the person both links, tell them about
  the emails, and ask before each create. Don't reuse an earlier answer.
  If the account is under review or suspended, tell the person and stop.
- If create organization warns that the agreement isn't recorded, it still
  exits 0 unless interrupted. The organization already exists, so don't create
  it again. Run the `datumctl terms accept` command it prints. The terms may
  have changed since the person agreed, so show them the text it prints and
  ask, then run it again with `--accept-terms`.
- Never retry create organization blindly: each run makes another one. If it
  says it doesn't know whether the organization was created, look for it with
  `datumctl get organizations`. If it isn't listed, that doesn't prove it wasn't
  created: wait at least 90 seconds and look again. If it still isn't listed,
  tell the person and let them check with support@datum.net. Don't create it
  again until they know.

## Safe starting points

```bash
datumctl version
datumctl login
datumctl get organizations
datumctl ctx
datumctl whoami
```
