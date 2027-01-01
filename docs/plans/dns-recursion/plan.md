# Stop the DNS loop on local clusters

Status: approved by Thomas on 2027-01-01, with the recommendations for D1
to D3. Implementation is in progress.

## Goal

A lookup of a name that does not exist must answer "not found" at once on a
local cluster. With images loaded into the cluster, that needs no setting.
Today the lookup hangs for more than a minute on kind unless the user has
set `dns.recursionCheck`, and with it the answer takes half a second and
rests on a guess.

A remote cluster must behave exactly as today.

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

1. The traffic-manager and the traffic-agent get one lookup implementation
   that asks the pod's DNS server directly. The code that goes through Go's
   resolver is removed. This holds on every cluster.
2. That lookup skips the upstream step for a request that carries the new
   field `cluster_only`.
3. The root daemon marks cluster names when `dns.recursionCheck` is on.
   With the setting off, it marks nothing, and every lookup behaves as
   today.
4. The chart turns `dns.recursionCheck` on for clients when the route
   controller is enabled.

### The setting

`dns.recursionCheck` keeps its name and its purpose: avoid the DNS loop. It
stops meaning "probe and guess" and starts meaning "do not send a cluster
name upstream".

It reaches the client in the same ways as today:

| Source | Who sets it |
|--------|-------------|
| `client.dns.recursionCheck` in the chart, delivered by the traffic-manager | whoever installs the traffic-manager |
| `dns.recursionCheck` in `config.yml` or in a kubeconfig extension | the user |

New: when `client.dns.recursionCheck` is not set in the chart, the chart
sets it to the route controller's enablement. That is true when
`routeController.enabled` is true, or when it is not set and
`image.registry` is `local` or starts with `localhost:`. A value that is
set by hand in the chart wins, also when it is false.

The template that builds the client config
(`templates/trafficManager-configmap.yaml`) already computes one value in
this way, for the node agent. The route controller's enablement is written
out in two templates today. It moves to one named template in
`_helpers.tpl`, and all three places use it.

So one switch says "this cluster runs on my workstation" for both routing
and DNS.

A user can turn the setting on in `config.yml`, but cannot turn it off
there when the chart turns it on. The client's merge only takes a value
that differs from the default, and the default is false. See decision D3.

### Two kinds of names

The root daemon sends a name to the cluster for one of these reasons. The
rules are in `shouldDoClusterLookup` in `pkg/client/rootd/dns/server.go`
today:

| Reason | Example | Kind |
|--------|---------|------|
| Single label | `foo` | cluster name |
| Ends with a search domain of the connection | `foo.<connected ns>` | cluster name |
| Ends with a mapped namespace | `foo.<ns>`, `foo.<ns>.svc` | cluster name |
| Ends with the cluster domain | `foo.<ns>.svc.cluster.local` | cluster name |
| Matches an include suffix | `db.private`, `api.internal.example` | outside name |

CoreDNS owns the answer for a cluster name. The upstream step almost never
helps there.

An outside name is the opposite. The user included the suffix because the
cluster can resolve it and the workstation cannot. The answer comes from
the node's DNS server, such as a private cloud zone, or from a mesh proxy.
The upstream step is the reason such a name is sent at all.

When an include suffix matches, the name counts as an outside name, also
when another rule matches too.

### The request

`LookupRequest` and `DNSRequest` in `rpc/manager` get one new true or false
field, `cluster_only`. It is an instruction to the one that resolves: ask
only the candidates inside the cluster domain. The traffic-agent's `Lookup`
uses the same `LookupRequest`, so `rpc/agent` needs no message of its own.

```
message LookupRequest {
  SessionInfo session = 1;
  string name = 2;
  bool cluster_only = 3;
}

message DNSRequest {
  SessionInfo session = 1;
  string name = 2;
  uint32 type = 3;
  bool cluster_only = 4;
}
```

The root daemon sets the field when the name is a `clusterName` and
`dns.recursionCheck` is on. This plan calls such a request marked. An
absent field means today's behavior: all candidates are asked.

The field is named after what the receiver must do, and not after the kind
of name. With the setting off, a cluster name is sent without it.

The traffic-manager and the traffic-agent know nothing about the setting.
They act on the field alone.

### The lookup

One new function in `pkg/dnsproxy` resolves a name and a record type by
asking the pod's DNS server directly. It uses the `miekg/dns` library,
which the traffic-manager and the traffic-agent already link. It is the
only lookup implementation on the cluster side.

1. Look the name up in the pod's `/etc/hosts`. A match is the answer. This
   keeps `hostAliases` working.
2. Read the pod's `/etc/resolv.conf` with `dns.ClientConfigFromFile`:
   servers, search list and `ndots`.
3. Get the candidate names from `ClientConfig.NameList`. It returns them in
   the order that a resolver tries them. The library wrote it after Go's own
   logic, so the rules are not copied here.
4. Only for a request with `cluster_only`: drop every candidate that is
   outside the cluster domain. A reverse name
   (`in-addr.arpa`, `ip6.arpa`) is kept.
5. Ask the DNS server for each remaining candidate, in order, until one
   gives an answer. A lookup of addresses asks for A and AAAA. An answer
   that was cut short is asked again over TCP.
6. Return the records and the result code as the DNS server gave them,
   under the name that was asked.

The function knows every name before it sends it. For a marked request, no
query leaves the pod for a name that CoreDNS would forward.

The result is the answer that the pod itself would get. These keep
working:

- the pod's namespace (`foo` becomes `foo.<pod-ns>.svc.cluster.local`)
- extra search domains from `dnsConfig.searches`
- `hostAliases`
- the order for a two-label name such as `web-0.nginx`: the pod of a
  headless service in the own namespace first, then service `web-0` in
  namespace `nginx`

### What the new function replaces

| Today | Where | After |
|-------|-------|-------|
| `net.DefaultResolver.LookupNetIP` | `Lookup` in the traffic-agent | the new function |
| `net.DefaultResolver.LookupNetIP` | `Lookup` in the traffic-manager | the new function |
| `dnsproxy.Lookup`: one branch per record type on a `net.Resolver`, with `lookupIP`, `useLookupName` and `svcFQN` | `LookupDNS` in the traffic-manager | the new function, with the asked record type |
| `MakeDNSError`, which turns a Go error into a DNS result code | all three | not needed for an answer. The result code comes from the DNS server |

Go's API hides the records. `LookupCNAME` returns one name and `LookupSRV`
filters what it gets. The branches in `dnsproxy.Lookup` rebuild records
from that. A direct query returns the real records for any type, so those
branches and their workarounds go away.

One use of Go's resolver stays: the traffic-manager's reverse lookup at
startup that finds the cluster domain (`cluster/info.go`). It is not a
lookup for a client.

### What must be carried over from Go's resolver

The new function does these itself, because Go's resolver no longer does:

- the hosts file
- a second server from `resolv.conf` when the first does not answer
- the `timeout` and `attempts` options, within the caller's deadline
- a retry over TCP for an answer that was cut short
- A and AAAA for a lookup of addresses, with the results merged

The library does not read the `rotate` option. The new function ignores it.

### Traffic-manager

- `Lookup` and `LookupDNS` (`cmd/traffic/cmd/manager/service.go`) call the
  new function and pass the mark from the request.
- The rules that append the client's namespace to a name stay. They exist
  because the traffic-manager runs in another namespace than the client
  asks from.

### Traffic-agent

- `Lookup` (`cmd/traffic/cmd/agent/server.go`) calls the new function and
  passes the mark from the request.
- The traffic-agent does not know the cluster domain today. It gets it
  from the traffic-manager when it connects, in the `SessionInfo` that
  answers `ArriveAsAgent`. See "The cluster domain for the traffic-agent"
  below.
- The traffic-agent keeps the cluster domain and clears the field in the
  `SessionInfo` that it stores, so the value is not sent back in later
  calls.
- A traffic-agent that did not get a cluster domain treats a marked request
  as an unmarked one.

### The cluster domain for the traffic-agent

`SessionInfo` has an optional field number 3, `install_id`. The
traffic-manager sets it to the client's own installation id in the answer
to `ArriveAsClient`. Nothing in this repository reads it. It was added in
2022 and the only code that touches it is the line that sets it.

The plan reuses that field:

- Field 3 is renamed to `cluster_domain`. A rename does not change the
  wire format.
- The traffic-manager sets it in the answer to `ArriveAsAgent`, and only
  there. It stops setting it for a client.
- The traffic-agent reads it, keeps the value, and clears the field.
- Node agents are not used for lookups today (`GetRandomAgent` skips them),
  so they need no change.

### Client

`shouldDoClusterLookup` answers yes or no today. It is replaced by
`classifyName`, which returns one of three kinds. The rules stay the same.
Only the answer gets richer:

| Kind | Meaning |
|------|---------|
| `localName` | not sent to the cluster |
| `clusterName` | sent to the cluster. Marked when `dns.recursionCheck` is on |
| `outsideName` | sent to the cluster, never marked |

Removed from the root daemon (`pkg/client/rootd/dns/server.go`): the probe
at connect (`performRecursionCheck`), the per-query guess
(`resolveWithRecursionCheck`), and the state and constants that only those
two use.

The DNS server becomes ready without the half second wait.

## What changes for a user

### On a remote cluster

Nothing, as long as the setting is off, which is the default there. The
lookup goes through new code, but it asks the same candidates in the same
order.

### On a local cluster

| Setup | Result |
|-------|--------|
| Images loaded into the cluster (`image.registry=local` or `localhost:*`) | The setting is on without any action. An unknown cluster name answers "not found" at once |
| Released images from `ghcr.io` on kind, minikube or Docker Desktop | One action: install with `routeController.enabled=true`, which that setup needs for the routing loop as well, or set `dns.recursionCheck: true` in the client config |

With the setting on:

- A cluster name never takes the upstream step.
- An outside name still takes it, so an include suffix on a local cluster
  still loops. Such a setting has little use there, because the cluster's
  upstream is the workstation. Today the guess cuts that loop after 500 ms.
  After this change nothing does.
- Two cases stop resolving through the cluster: a short name that only the
  node's search domain answers, and a real host such as `foo.dev` when a
  namespace named `dev` is mapped. On a local cluster the node's DNS server
  is the workstation, so I expect no loss.

## Compatibility

| Client | Setting | Traffic-manager and traffic-agent | Result |
|--------|---------|-----------------------------------|--------|
| new | off | new or old | as today |
| new | on | new | the design above |
| new | on | old | the field is ignored. An unknown name loops. Today this mix answers in 0.5 s, because the guess still exists |
| new | on | new traffic-agent, old traffic-manager | the traffic-agent gets no cluster domain and asks all candidates. An unknown name loops |
| old | any | new | the field is absent. All candidates are asked. The old client's own check works as today |

The third row is accepted: on a local setup the traffic-manager and the
traffic-agents are replaced together with the client (Thomas, 2027-01-01).

Every lookup on every cluster goes through new code. The answers should be
the same as today. The regression suite for DNS runs against it on each
run, and the whole suite depends on it.

No config key is removed, so no existing `config.yml`, chart value or
kubeconfig extension breaks.

Field 3 of `SessionInfo` across versions:

| Sender | Receiver | What happens |
|--------|----------|--------------|
| new traffic-manager | old client | the field is not set. No client in this repository reads it |
| old traffic-manager | new client | the field holds the install id under the new name. A client never reads it |
| old traffic-manager | new traffic-agent | the field is not set. See the fourth row of the first table |
| new traffic-manager | old traffic-agent | the field holds the cluster domain. The old traffic-agent ignores it and sends it back, and the traffic-manager does not read it |

The client stores its `SessionInfo` as JSON in its cache. The key of field
3 changes with the rename. Nothing reads that value.

## Tests

Regression tests in `regression_test/suites/dns`, run against a real
cluster. The regression harness installs with a local registry, so the
setting is on.

1. An unknown name in a connected namespace answers "not found" within two
   seconds through the traffic-manager. On kind-dev this fails without the
   change: the lookup does not finish in 60 s.
2. The same with a traffic-agent connected, so the agent path is the one
   that resolves. This path was not measured during the design.
3. The existing `Test_ServiceNameForms` and `Test_HeadlessPodSubdomain`
   must pass unchanged. They cover the name forms that must keep working.
4. A workload with a `hostAliases` entry: the alias resolves through the
   traffic-agent.
5. One record type other than A and AAAA, such as the SRV record of a
   service port, so `LookupDNS` has a test on a cluster.

Chart test in `regression_test/golden` for the client config that the
chart writes: `recursionCheck` is true for a local registry, follows
`routeController.enabled`, and a value set by hand wins, also when false.

Unit tests for the new function, against a DNS server that the test starts
itself: the candidates are asked in the resolver's order, a name in the
hosts file is answered without a query, a cut-short answer is asked again
over TCP, and for a marked request no name outside the cluster domain
reaches the server. The cluster path cannot show which queries were never
sent, so this needs unit tests. They replace the tests in
`pkg/dnsproxy/lookup_test.go`.

One unit test in the root daemon: `classifyName` with one case per row of
the table under "Two kinds of names", and no mark at all when the setting
is off. A cluster cannot
show what was marked.

Tests 1 and 2 only prove the fix on a cluster that loops. CI runs on
minikube with a local registry. Whether that setup loops is not known, so
the fix is verified on kind-dev.

## Docs and changelog

- `docs/reference/config.md`: rewrite `recursionCheck`. It says what the
  setting does now, that the chart turns it on together with the route
  controller, and that an include suffix is not covered.
- `docs/reference/routing.md`: rewrite "DNS recursion" to match.
- `docs/reference/route-controller.md`: say that enabling the route
  controller also turns on `dns.recursionCheck` for clients.
- `charts/telepresence-oss/README.md` and `values.schema.yaml`: the default
  of `client.dns.recursionCheck`.
- `CHANGELOG.yml`: one `change` entry.

## Decisions

All three are decided as recommended.

| Id | Question | Decision |
|----|----------|----------|
| D1 | Field 3 of `SessionInfo` gets a new meaning. Code outside this repository that reads it as an install id, such as a fork or a private traffic-manager, would get an empty value from a new traffic-manager | Accept it. Nothing in this repository reads the field |
| D2 | Version | 2.37.0. It replaces the lookup code on every cluster and changes what a setting does, which is more than a patch |
| D3 | A user cannot turn the setting off in `config.yml` when the chart turns it on | Accept it. The chart is the place to turn it off, with `client.dns.recursionCheck=false`. The other choice is a setting with three states, which changes the config type |

## Not verified yet

- The new function itself. Nothing of it is built. The two library
  functions it relies on exist in the version in use, 1.1.74.
- That a direct lookup gives the same answer as Go's resolver for every
  name form and record type that works today. The regression tests cover
  the common forms. Record types other than A and AAAA have no regression
  test today.
- Whether a pod with a mesh sidecar answers the direct queries in the same
  way as queries from Go's resolver. Both go to the server in
  `resolv.conf`, so I expect no difference.
- Whether the loop also exists for reverse lookups. They are kept as
  candidates in this plan.
- How a mapping (`dns.mappings`) is classified. I expect the kind of the
  name it points to. I have not read that code path.
- Whether the chart's schema accepts `client.dns.recursionCheck` today. I
  did not find the key in `values.schema.yaml`.
- Whether a connect from a containerized daemon (`--docker`) can loop. The
  current check is skipped there. The new mark is not.
- Behavior on minikube, k3d and Docker Desktop. Only kind was measured.

## Work items

1. `rpc/manager`: the field `cluster_only` in `LookupRequest` and
   `DNSRequest`. Rename field 3 of `SessionInfo` to `cluster_domain`.
2. `pkg/dnsproxy`: the direct lookup function and its unit tests. Remove
   `Lookup`, `lookupIP`, `useLookupName`, `svcFQN` and what only they use.
3. Traffic-manager: call the function in `Lookup` and `LookupDNS`. Set
   the cluster domain in the answer to `ArriveAsAgent`, and stop setting
   field 3 in the answer to `ArriveAsClient`.
4. Traffic-agent: keep the cluster domain from the arrival and clear the
   field, call the function in `Lookup`.
5. Root daemon: `classifyName` in place of `shouldDoClusterLookup`, the
   mark in both requests when the setting is on, and the unit test. Remove
   the probe and the guess.
6. Chart: the named template for the route controller's enablement, the
   computed `client.dns.recursionCheck`, the schema, the golden test.
7. Regression tests 1, 2, 4 and 5.
8. Docs and changelog. Remove this plan in the last commit.
