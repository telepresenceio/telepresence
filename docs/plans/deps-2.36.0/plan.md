# Dependency upgrade for 2.36.0

Status: for review. Nothing below is implemented except the gvisor part.

## Goal

Ship 2.36.0 with four dependency moves, and use what the new versions
offer to make our own code simpler where that is a real gain.

| Dependency | From | To | State |
|---|---|---|---|
| `gvisor.dev/gvisor` | 2026-11-24 | 2026-12-29 | Done on `thallgren/gvisor-update` |
| `github.com/spf13/pflag` | v1.0.10 | v1.1.0 | Planned |
| `helm.sh/helm` | v3.22.2 | v4.3.3 | Planned |
| `github.com/cenkalti/backoff` | v4.3.0 | v7.1.5 | Planned |
| `k8s.io/*` | v0.37.4 | v0.37.4 | Stays held, see below |

### Kubernetes 0.38 stays held

Helm 4 does not lift the hold yet. Helm v4.3.3 is the newest release
and requires `k8s.io/*` v0.37.2. Against v0.38.0 it fails to compile
with the same error as Helm 3 (`DeleteWithResult` is missing in
`pkg/action/lazyclient.go`). Helm `main` fails the same way.

Our own code is ready. With two stub methods in a local copy of Helm,
the whole repository builds and vets against v0.38.0. So the move is a
version bump once Helm releases support for it.

## Decisions needed

Each has my recommendation first.

### D1. Helm wait strategy

Helm 4 requires an explicit strategy. An empty one is a runtime error.

- **Recommended: `legacy`.** It polls as Helm 3 did.
- `watcher` lists and watches every resource kind in the release, and
  also ReplicaSets and Pods. The installer role that
  `telepresence rbac generate install` produces does not grant that.

### D2. Server-side apply

Helm 4 uses server-side apply for new installs, and `auto` for
upgrades. `auto` keeps the method of the existing release.

- **Recommended: off for install, `false` for upgrade.** This is the
  Helm 3 behavior.
- With it on, the installer role needs the `patch` verb for a fresh
  install, the traffic-manager's own updates of its ConfigMap can
  conflict with the next upgrade, and the field manager is named after
  the executable.

### D3. Kubernetes version for renders without a cluster

Helm 3 assumed 1.20. Helm 4 uses the linked client-go version, 1.37.
`rbacgen.RenderChart` sets none.

A side-by-side render shows the effect: with Helm 4 the namespaced
render drops the `services create` rule, because the chart adds it only
below 1.33. The generated installer RBAC and the planned objects of
`telepresence setup` come from this render. The unit and golden tests
cannot see it, because Helm 4 reports 1.20 when it runs under
`go test`.

- **Recommended: set 1.20 explicitly** in `RenderChart` and in lint.
  The output stays what it is today.

### D4. Helm log levels

Helm 4 logs through `slog` with levels, and most progress lines are at
debug. Today the client logs every Helm line at info.

- **Recommended: pass our `clog` handler to Helm as it is** and accept
  that the Helm progress lines move to debug. This is the one real
  simplification that Helm 4 gives us: our log adapter goes away.
- Alternative: a small handler that raises Helm's debug lines to info.
  It keeps today's log content and adds code.

### D5. Uninstall reports what it skipped

Helm 4 skips resources that it cannot show the release owns. No option
turns that off. The list is in the response, which we discard today.

- **Recommended: print the skipped resources as a warning** after
  `telepresence helm uninstall`.

### D6. One pull request or two

- **Recommended: one branch, `thallgren/deps-2.36.0`,** with the two
  gvisor commits first and then one commit per dependency. A CI run
  takes about 50 minutes, and the parts do not depend on each other
  for review.
- Alternative: open the gvisor pull request now, since it is ready, and
  the rest afterwards.

### D7. Cleanups that the new versions did not cause

Found during the research. All could have been done before.

| Cleanup | Recommendation |
|---|---|
| `pullCoreChart` can use `loader.LoadFile` | Include, the lines are ported anyway |
| One helper for the repeated release type assertion | Include, new with Helm 4 |
| `AddStaticNeighbor` and `RemoveNeighbor` in `pkg/vif` have had no caller since they were added | Include |
| `getHelmRelease` could use `action.NewGet` | Leave, it differs for superseded revisions |
| Three hand-written retry loops in `pkg/client/userd/trafficmgr`, one ignores cancellation while it sleeps | Leave for a separate change |

### D8. Changelog entries for 2.36.0

- **Recommended: three entries** in a new 2.36.0 block.
  1. Bugfix: closing the VIF on Linux could hang.
  2. Change: Telepresence uses Helm 4. It names the quieter Helm
     logging and the uninstall warning.
  3. Change: help for boolean flags shows `[=true|false]`.

## Work items

One commit each, in this order.

### 1. gvisor (done)

`fe0f649f4` updates gvisor. `9eac2de33` makes the Linux device the
only owner of closing the link endpoint, with a test that fails without
the fix.

Small follow-up in the same area: the connection id formatter in
`pkg/vif/stack.go` prints the `netip` values directly. That leaves
`iputil.JoinIpPort` without callers, so it goes.

### 2. pflag 1.1.0

- Bump the root module and `cmd/cobraparser`.
- `genyaml --loglevel`: put a back-quoted `level` in the usage text, so
  that help shows `--loglevel level` and no Go type.
- `cmd/cobraparser`: make the expression that reads docker compose help
  accept `--flag[=true|false]`. Our bump does not need it. A compose
  release built with pflag 1.1 would, and would lose flags. A unit test
  covers the expression, because it is a parsing edge case that no
  cluster test reaches.
- Regenerate the CLI reference. About 97 pages change.

pflag 1.1.0 offers nothing that simplifies our code. Its one new
feature passes unknown flags on as arguments. For the `docker run` and
`curl` flag scan it changes behavior: `-h host` is read as a help
request and `--` is swallowed.

### 3. backoff v7.1.5

15 files, 17 retry calls. Every call changes shape: the context comes
first, the policy is an option, and the operation returns a value.

Rules that keep today's behavior:

- **No time limit where there is none today.** v7 stops every retry
  after 15 minutes by default. Without an explicit "no limit", a
  watcher stream or an SFTP mount that had run that long would not be
  retried after a failure.
- **Counts plus one.** v4 counted retries, v7 counts attempts.
- **Unwrap the error** with `backoff.LastError` wherever it is returned
  or shown. v7 wraps it in text such as `retries exhausted`.
- **Cancellation.** v7 reports the cause of a cancelled context. Our
  session contexts carry causes such as "connector Disconnect request".
  `pkg/grpc/watcher` must still return nil on a normal disconnect.
- **Policies start from `NewExponentialBackOff()`** and assign fields.
  A struct literal in v7 means no jitter and no cap.

Simplifications:

- Ten sites lose the pattern "declare outside, assign inside the
  closure", because the retry returns the value.
- `cmd/traffic/cmd/agent/server.go` loses its extra timeout context and
  the error substitution that follows it.
- Two policies in `pkg/client/k8s/connect.go` shrink from a struct
  literal of 6 or 7 fields to two lines.

### 4. Helm 4.3.3

Starts from the trial port, which builds and has no hacks. It made
three choices silently, and D1 to D3 replace them.

- Import moves, the `Releaser` type assertion, `RollbackOnFailure`,
  `DryRunStrategy`, `NewPull`.
- D1 to D5 as decided.
- The two make files that read the Helm version from the module path.
- Licenses: Helm 4 adds a WebAssembly runtime and other modules. The
  license check must pass.
- The client binary grows by 6.5 MB (5.2 percent). The traffic-manager
  and traffic-agent link no Helm and do not change.

### 5. Changelog and generated files

A new 2.36.0 block with `date: (TBD)`, then `make generate` and
`make docs-files`.

## Verification

- **Regression run on kind-dev** with all three images, whole suite.
  Every manager install, upgrade and uninstall goes through Helm.
  `suites/auth/generate_install.go` covers the restricted installer.
- **Compatibility subset in both directions** against 2.35.2: the new
  client upgrades a release that Helm 3 made, and the released client
  meets a release that Helm 4 made.
- **New regression assertion:** the namespaced render of
  `rbac generate` contains the `services create` rule.
- **Unit tests** only where a cluster cannot force the case: the
  cobraparser expression, and the watcher's return value when its
  context is cancelled with a cause.
- **Lint** for Linux, Windows and macOS, and the license check, in CI.

## Risks

- Helm 4 behavior on a cluster is unverified until the regression run.
  So far it was only compiled and unit tested.
- The license check for the new Helm 4 modules is unverified.
- Windows and macOS builds with Helm 4 are unverified.

## Out of scope

- **The netstack dial path** (`DialTCP`, `DialUDP`, `toFullAddr` in
  `pkg/vif`). It came with the Teleroute network driver in June 2025
  and was narrowed to routed addresses a month later. `DialUDP` has a
  bug: it converts the wrong address and never sets the remote one. No
  test reaches the path. It needs its own change with a Docker
  regression test, not a deletion.
- **Device close on macOS and Windows.** There the stack and the device
  both close the device. This is not new and was not tested here.
- **Kubernetes 0.38**, until Helm supports it.
