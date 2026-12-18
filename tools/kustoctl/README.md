# Kusto commands

This module provides Cobra commands for embedding in a consuming CLI; it does not
contain a standalone `main` package. Register
`cleanpermissions.NewCleanPermissionsCommand()` from
`github.com/Azure/ARO-Tools/tools/kustoctl/cmd/cleanpermissions` to expose
`clean-permissions` alongside the existing entity-group and script commands.

The calling CLI must supply a logger in its command context using
`logr.NewContext`. A missing or zero-value logger is an error.

## Clean permissions

`clean-permissions --subscription-id <subscription-id>` scans **every Kusto
cluster in the specified subscription**, including all resource groups. It reports
matching cluster principal assignments and database principals without changing
them. Add `--execute` to apply removals.

When no identity selector is set, cleanup uses the AME preset below. Setting any
nonempty selector disables the entire preset; only supplied selectors match.

| Flag | Default | Meaning |
| --- | --- | --- |
| `--include-types` | `User` | Comma-separated or repeated principal types: `User`, `Group`, `App` |
| `--email-domain` | AME preset: `ame.gbl` | Exact email-domain suffix, including the `@` boundary |
| `--tenant-id` | AME preset: `33e01921-4d64-4f8c-a055-5bdaffd5e33d` | Tenant ID or final `;<tenant-id>` suffix in a database principal's FQN |
| `--tenant-name` | AME preset: `MS Azure Cloud` | Exact tenant display name |
| `--execute` | `false` | Apply changes instead of dry-run |
| `--timeout` | `10m` | Deadline for the entire sweep, including discovery and polling |
| `--cloud` | `public` | `public`, `dev`, `ff`, or `mc` |

A principal must have an explicitly included type and match **any** active
identity selector (case-insensitive). Selectors are alternatives, not an AND
filter. For example, supplying only `--tenant-id` matches that tenant ID or its
FQN suffix, without matching the AME email domain or display name. AME's tenant
display name is `MS Azure Cloud`.

Apps and managed identities are represented as `App` and are **preserved by
default**, as are groups. Explicitly including `App` also targets managed
identities; use that override with care. Unmatched principals and their other
permissions are never removed.

An explicit subscription ID is required. Dry-run still authenticates and reads
Azure. The caller needs permission to list clusters, assignments, databases, and
database principals. Execution additionally needs cluster principal-assignment
deletion and database principal-removal permissions.

All discovery finishes before deletion starts. Clusters are processed in
parallel, with sequential mutations within each cluster. Cleanup includes
database grants that have no ARM principal-assignment resource.

Discovery and removal failures are logged and returned as errors. Successfully
fetched data, including earlier pages of a failed listing, is still processed.
Individual failures do not cancel other work; caller cancellation or timeout
stops further requests. An initial assignment DELETE error or an unknown deletion
outcome stops further mutations on that cluster; other clusters continue.
There is no rollback of successful removals.

## Pipeline step

`KustoCleanPermissions` is a native step type in the pipelines module:

```yaml
resourceGroups:
- name: cleanup
  resourceGroup: '{{ .global.resourceGroup }}'
  subscription: classic-global
  steps:
  - name: cleanKustoPermissions
    action: KustoCleanPermissions
    execute: 'false'
    includeTypes:
    - User
    timeout: 10m
    identityFrom:
      resourceGroup: global
      step: output
      name: identity
```

Only `identityFrom` is required in addition to the normal step metadata. Optional
`emailDomain`, `tenantId`, and `tenantName` select matching identities. If any is
set, omitted selectors are inactive; if none is set, the AME preset applies.
`execute` is a string to support templated boolean configuration; omitted means
dry-run.

The **subscription**, not the enclosing resource group's Azure resource group,
defines the sweep scope. Arrange execution constraints so a subscription-wide
sweep is not repeated concurrently for each region.

Execution adapters live in consuming repositories. They must map this action to
`clean-permissions`, supply the resolved subscription ID and rollout cloud, use
`identityFrom`, and forward only specified optional fields so CLI defaults remain
intact.
