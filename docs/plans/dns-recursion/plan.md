# Stop the DNS loop on local clusters

Status: draft for review. Nothing is implemented.

## Goal

A lookup of a name that does not exist must answer "not found" at once on a
local cluster, without any client setting. Today it hangs for more than a
minute on kind unless the user has set `dns.recursionCheck`.

## The problem

A pod resolves a name through its search list. For `nosuch.rtest-app`, asked
from a pod in namespace `rtest-app`, the resolver tries:

1. `nosuch.rtest-app.rtest-app.svc.cluster.local`
2. `nosuch.rtest-app.svc.cluster.local`
3. `nosuch.rtest-app.cluster.local`
4. `nosuch.rtest-app.<node search domain>`, if the node has any
5. `nosuch.rtest-app` as it is

CoreDNS answers 1 to 3 itself. It forwards 4 and 5 to the DNS server that
the node uses. This plan calls that forward the upstream step.

On a cluster that runs on the workstation, the node's DNS server leads back
to the workstation's resolver, which asks Telepresence again:

```
root daemon DNS -> traffic-manager or traffic-agent -> CoreDNS
      ^                                                   |
      |                                                   v
workstation resolver <- container runtime DNS <- node's DNS server
```

Each round ends after the 4 second lookup timeout, and the system resolver
retries.

Measured on kind-dev on 2027-01-01, route controller running, no
traffic-agent connected:

| Lookup | Default config | `dns.recursionCheck: true` |
|--------|----------------|----------------------------|
| `traffic-manager.rtest-manager` (exists) | 0.0 s | 0.0 s |
| `nosuch.rtest-app` | no answer within 60 s | "not found" in 0.5 s |
| `nosuch.rtest-app.svc.cluster.local` | "not found" in 0.0 s | "not found" in 0.0 s |

The route controller cannot help. It drops packets to pod and service
addresses. It does not see a DNS forward.

### Why the current check is not enough

- It is off by default, so most users never get it.
- It guesses. A query counts as a loop when a lookup of the same name and
  type has been running for 500 ms. A second query for a name whose real
  lookup is slow gets a wrong "not found".
- Every unknown name still costs 500 ms and one trip around the loop.
- The probe that arms it delays connect by at least half a second.

## Design

The cluster side stops using the upstream step on a local cluster. The
client does nothing.

### The gate

A new chart value with the same three states as `routeController.enabled`:

```yaml
clusterDNS:
  # skipUpstream makes the traffic-manager and the traffic-agents resolve
  # only names that the cluster's DNS owns:
  #   null (default) - on when image.registry is "local" or starts with "localhost:"
  #   true           - always on
  #   false          - always off, even on local clusters
  skipUpstream: ~
```

The test for a local cluster is written twice in the chart today, once in
each route controller template. It moves to one named template in
`_helpers.tpl`, and all three places use it.

The chart resolves the value to true or false and hands it to the
traffic-manager as an environment setting.

### The lookup

One new function in `pkg/dnsproxy` resolves a name and a record type by
asking the pod's DNS server directly. It uses the `miekg/dns` library,
which the traffic-manager and the traffic-agent already link. They both
call it when the gate is on.

1. Look the name up in the pod's `/etc/hosts`. A match is the answer. This
   keeps `hostAliases` working.
2. Read the pod's `/etc/resolv.conf` with `dns.ClientConfigFromFile`:
   servers, search list and `ndots`.
3. Get the candidate names from `ClientConfig.NameList`. It returns them in
   the order that a resolver tries them. The library wrote it after Go's own
   logic, so the rules are not copied here.
4. Drop every candidate that is outside the cluster domain. A reverse name
   (`in-addr.arpa`, `ip6.arpa`) is kept.
5. Ask the DNS server for each remaining candidate, in order, until one
   gives an answer. A lookup of addresses asks for A and AAAA. An answer
   that was cut short is asked again over TCP.

The function knows every name before it sends it, so no query leaves the
pod for a name that CoreDNS would forward.

The result is the answer that the pod itself would get, minus the upstream
step. These keep working:

- the pod's namespace (`foo` becomes `foo.<pod-ns>.svc.cluster.local`)
- extra search domains from `dnsConfig.searches`, when they lie inside the
  cluster domain
- `hostAliases`
- the order for a two-label name such as `web-0.nginx`: the pod of a
  headless service in the own namespace first, then service `web-0` in
  namespace `nginx`

With the gate off, both callers keep today's code, which uses Go's
resolver. A remote cluster sees no change.

I first planned to keep Go's resolver and trap its queries on the
connection to the DNS server. That decodes each query a second time only to
learn a name that the caller already had. The direct lookup avoids it.

### Traffic-manager

- `Lookup` (`cmd/traffic/cmd/manager/service.go`) calls the new function
  when the gate is on. The rule that appends the client's namespace to a
  single-label name stays.
- `LookupDNS` calls the new function with the asked record type when the
  gate is on, and returns the records as the DNS server gave them.
- The traffic-manager already knows the cluster domain.

### Traffic-agent

- The agent config (`agentconfig.Sidecar`) gets the gate and the cluster
  domain. The generator (`pkg/agentmap/generator.go`) already has the
  cluster domain and gets the gate from the traffic-manager's environment.
- `Lookup` (`cmd/traffic/cmd/agent/server.go`) calls the new function when
  the gate is on.
- Node agents are not used for lookups today (`GetRandomAgent` skips them),
  so they need no change.

### Client

Removed from the root daemon (`pkg/client/rootd/dns/server.go`):

- the probe at connect (`performRecursionCheck`)
- the per-query guess (`resolveWithRecursionCheck`)
- the state and constants that only those two use

The DNS server becomes ready without the half second wait.

## What is lost when the gate is on

- A name that only the node's DNS server can answer is "not found" through
  the cluster. On a looping cluster that server is the workstation, which
  sends the name straight back, so I expect no real loss. This is reasoning
  from the measured loop. It is not tested.
- A name outside the cluster domain that a mesh DNS proxy or a CoreDNS
  plugin (`hosts`, `rewrite`) answers is also "not found". The current check
  keeps such a name when the answer arrives within 500 ms.
- A cluster installed with `image.registry=local` that does not loop loses
  the upstream step without need. `clusterDNS.skipUpstream=false` turns the
  gate off.

## Who is covered

| Setup | Covered |
|-------|---------|
| Images loaded into a local cluster (`image.registry=local` or `localhost:*`) | Yes, automatically |
| Released images from `ghcr.io` on kind, minikube or Docker Desktop | Only with `clusterDNS.skipUpstream=true` |
| Remote cluster | Not affected, gate is off |
| New client, old traffic-manager or traffic-agent, local cluster | No. An unknown name hangs, as it does today by default |

The last row is accepted: on a local setup the traffic-manager and the
traffic-agents are replaced together with the client (Thomas, 2027-01-01).

## Compatibility

- `rpc/manager` and `rpc/agent` do not change.
- The agent config gets new optional fields. An old traffic-agent ignores
  them. A new traffic-agent with an old config has the gate off.
- `dns.recursionCheck` can arrive from three places: the user's
  `config.yml`, the chart value `client.dns.recursionCheck`, and a
  kubeconfig extension. The first only logs an error for an unknown key and
  loads the rest. The kubeconfig extension is parsed strictly, so an unknown
  key there fails the connect. See decision D3.

## Tests

Regression tests in `regression_test/suites/dns`, run against a real
cluster:

1. An unknown name in a connected namespace answers "not found" within two
   seconds through the traffic-manager. On kind-dev this fails without the
   change: the lookup does not finish in 60 s.
2. The same with a traffic-agent connected, so the agent path is the one
   that resolves. This path was not measured during the design.
3. The existing `Test_ServiceNameForms` and `Test_HeadlessPodSubdomain`
   must pass unchanged. They cover the name forms that must keep working.
4. A workload with a `hostAliases` entry: the alias resolves through the
   traffic-agent with the gate on.

Chart test in `regression_test/golden`: the gate is on for a local
registry, off for `ghcr.io`, and follows an explicit `true` or `false`.

One unit test for the new function, against a DNS server that the test
starts itself: the candidates inside the cluster domain are asked in order,
no other name reaches the server, and a name in the hosts file is answered
without a query. The cluster path cannot show which queries were never
sent, so this needs a unit test.

Tests 1 and 2 only prove the fix on a cluster that loops. CI runs on
minikube with a local registry. Whether that setup loops is not known, so
the fix is verified on kind-dev.

## Docs and changelog

- `docs/reference/routing.md`: rewrite "DNS recursion" to describe the gate.
- `docs/reference/config.md`: remove `recursionCheck`, or mark it as
  ignored (D3).
- `docs/reference/route-controller.md`: one line that points to the DNS
  gate, since both exist for the same reason.
- `charts/telepresence-oss/README.md` and `values.schema.yaml`: the new
  value.
- `CHANGELOG.yml`: one `change` entry for the gate and the removed check.

## Decisions for Thomas

| Id | Question | My recommendation |
|----|----------|-------------------|
| D1 | Name of the chart value | `clusterDNS.skipUpstream` |
| D2 | Own value, or follow `routeController.enabled` | Own value with the same automatic rule. The route controller needs a privileged DaemonSet that someone may turn off |
| D3 | What happens to `dns.recursionCheck` | Keep the key accepted and ignored, with one warning in the log, so that an existing kubeconfig extension or chart value does not break a connect. Remove it from the docs |
| D4 | Version | 2.37.0. It adds a chart value and removes a client behavior, which is more than a patch |
| D5 | Docs for released images on a local cluster | Add a short section that tells the user to set `clusterDNS.skipUpstream=true` and `routeController.enabled=true` |

## Not verified yet

- The new function itself. Nothing of it is built. The two library
  functions it relies on exist in the version in use, 1.1.74.
- Whether a pod with a mesh sidecar answers the direct queries in the same
  way as queries from Go's resolver. Both go to the server in
  `resolv.conf`, so I expect no difference.
- Whether the loop also exists for reverse lookups. They pass through
  unchanged in this plan.
- Whether a change of the agent config restarts the pods that already have
  a traffic-agent.
- Whether a connect from a containerized daemon (`--docker`) can loop. The
  current check is skipped there.
- Behavior on minikube, k3d and Docker Desktop. Only kind was measured.

## Work items

1. Chart: the named template for "local cluster", the new value, the
   schema, the environment setting, the golden test.
2. `pkg/dnsproxy`: the direct lookup function and its unit test.
3. Traffic-manager: read the setting, call the function in `Lookup` and
   `LookupDNS`, pass the gate to the agent config generator.
4. Traffic-agent: the agent config fields, call the function in `Lookup`.
5. Root daemon: remove the probe and the guess. Handle the config key as
   decided in D3.
6. Regression tests 1, 2 and 4.
7. Docs and changelog. Remove this plan in the last commit.
