---
format: https://specscore.md/decision-specification
status: Approved
---

# Decision: Sneat Workbench and Sneat Cockpit have distinct product identities

**Status:** Approved
**Date:** 2026-12-02
**Owner:** alex
**Tags:** workbench,cockpit,branding,hosted,compatibility
**Source Idea:** —
**Supersedes:** 0005-sneat-dev-desk
**Superseded By:** —

## Context

Workbench automates development work from the command line. Cockpit connects machines, repositories and work across the development environment. The earlier Desk proposal introduced a separate public name for the hosted service and proposed retiring the hosted Cockpit name.

## Decision

Sneat Workbench is the CLI product. Its executable remains `wb`. Sneat Cockpit is the web control centre, including the owner session served by Workbench and the signed-in hosted application. Product information lives at [Workbench](https://sneat.dev/workbench/) and [Cockpit](https://sneat.dev/cockpit/). The hosted app's canonical origin is [cockpit.sneat.dev](https://cockpit.sneat.dev/).

## Rationale

The two names describe how developers use the products. Workbench can run on its own. Cockpit can integrate Workbench capabilities alongside other development services. Hosting and trust boundaries remain visible through the local and hosted connection flows.

## Declined Alternatives

### A different name for the hosted service

The earlier Desk proposal gave the hosted service a separate name. This split obscured its relationship to the local Cockpit.

## Consequences at Decision Time

Publish `wb cockpit` machine-connection commands and retain the established `wb desk` commands, wire routes, account grants, configuration and saved credentials. Use the existing service origins for previously enrolled machines. Moving a credential to a different service requires a new machine approval. Cockpit uses the existing Apache 2.0 licensing and supports free self-hosting.

## Observed Consequences

The [Cockpit architecture](../../docs/cockpit.md) describes the local owner session, hosted application and enrollment protocol. Hosted cutover requires DNS, TLS and authentication configuration at the canonical origin.

## Affected Features

- [Cockpit](../features/cockpit/README.md)
- [Cockpit Views](../features/cockpit-views/README.md)
- [Cockpit machine connection](../features/desk-connect/README.md)
