# Native module boundary

Native Node modules are compile-time features under `modules/`. The product
selects them explicitly in its Node assembly; the Desktop
[Harness](../internal/assembly/host/harness.go) enables none by default. Modules
must not use global registration.

## Imports

The following are the only permitted direct imports from this repository's
`internal/` tree. Paths are relative to the Go module
`github.com/ai-poet/cheaprouter-harness` and match exact packages, not subtrees:

- `internal/node/moduleapi`
- `internal/protocol`
- `internal/node/agent/canonical`
- `internal/node/agent/engine`
- `internal/node/agent/operations`
- `internal/node/agent/prompt`
- `internal/node/store` (types only, for example `store.AgentInvocation`)

All other repository internal imports are prohibited, including the
`internal/node` root package, `internal/node/admission`, `internal/node/process`,
and `internal/desktop` and its descendants. The internal allowlist does not
check standard-library, third-party, or non-internal imports. `sdk/native/**`
is the product-facing facade; in-tree modules use `moduleapi` and must not use
the SDK to obtain or hold a `*node.Node`.

## Scoped access and ownership

Modules access Node only through the scoped `Host` passed to them, including
explicit optional capabilities on that host such as `SessionApprovalHost`.
They must not hold a `*node.Node`, use the store directly, or open their own
SQLite connections. Use `Host` for Node-owned persistence or an explicit
product-owned storage interface such as `ProjectTaskBoard` for board cards.
Node retains project and recipient authorization and owns execution. Its
built-in local board implements `ProjectTaskBoard` in the same store transaction
as turn admission. This does not enable module-scoped task tools.

## Host freeze

[`moduleapi.Host`](../internal/node/moduleapi/host.go) is frozen to exactly these
17 methods:

1. `WorkspaceTool`
2. `ScopedTool`
3. `LocalNodeID`
4. `Now`
5. `CurrentUser`
6. `ProjectExists`
7. `CheckProjectAccess`
8. `CheckSessionAccess`
9. `ReadSession`
10. `ReadProjectCatalog`
11. `ListTeams`
12. `PutTeam`
13. `ListRoles`
14. `PutRole`
15. `PublishNotification`
16. `ResolveModel`
17. `ListProjectSessions`

Any addition requires the calling product milestone ID in the pull request
description and must update both the boundary test's expected set and this list.

## Boundary check

Run `just check-module-boundary` from the repository root. It runs
`go test -count=1 ./internal/node/moduleapi`; the existing CI Go test suite also
includes this package.

The guard checks direct Go imports under `modules/`, including test files and
files behind build tags. It compares the complete set of `Host` method names,
not their signatures. Store types-only use, scoped access, SDK use, storage
ownership, the ban on global registration, and milestone IDs are review rules,
not checks performed by the guard.
