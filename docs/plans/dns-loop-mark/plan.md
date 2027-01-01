# Recognize a lookup that comes back from the cluster

Status: draft for review. Nothing in this plan is implemented, except the
regression test that shows the problem.

## Goal

On a local cluster, a lookup of a name under `dns.includeSuffixes` that
does not exist must end with "not found" at once. The root daemon must
know for certain that a query is its own lookup coming back. It must not
guess from timing or from the number of queries for a name.

## The problem

This pull request removed the check that the root daemon used up to 2.36.
That check covered one case that the new design does not: a name that is
not a cluster name, but is sent to the cluster because it matches an
include suffix.

Measured on kind-dev with `dns.recursionCheck` on, `.tptest` as include
suffix, and lookups that ask for both address families:

| Lookup of an unknown name under the suffix | 2.36.1 | This branch |
|--------------------------------------------|--------|-------------|
| `getent ahosts` | not found in 0.5 s | not found after 120 to 140 s |
| Python `getaddrinfo` | "Name or service not known" in 0.5 s | "Temporary failure in name resolution" after 140 s |
| Lookups sent to the cluster | 1 | 24 to 28 |

What happens:

1. The root daemon sends the lookup of `nosuch.tptest` to the cluster.
2. The cluster's DNS server cannot answer it and forwards it to its
   upstream server, which is the workstation.
3. The query arrives at the Telepresence DNS server. It is for a name that
   is already being looked up, so it waits for that lookup.
4. The first lookup waits for the cluster, and the cluster waits for the
   answer to the query in step 3. Both end at the lookup timeout of 4 s.
5. A failed lookup is not cached. The system resolver has sent the query
   again in the meantime, and each repeat starts the next round.

The check in 2.36 answered the query in step 3 with "not found" when the
first lookup was still running after 0.5 s. That is a guess. A second
query for a name can arrive for many other reasons, and the check also
missed a returning query of another type than the one in flight.

## Design

The cluster side marks its query in the letter case of the name. The root
daemon recognizes the mark when the query comes back.

DNS names are compared without regard to case, but the case is passed on
unchanged. A DNS server that forwards a query sends the name as it got
it. The name is the one field that every hop has to copy. The query ID
and DNS options are not: a resolver that builds its own upstream query
sets a new ID and drops the options.

### The mark

The mark is a pattern of upper and lower case over the letters of the
name. It is computed from two inputs that both sides have: the ID of the
client's session and the name in lower case.

1. Compute SHA-256 over the session ID, a zero byte, and the fully
   qualified name in lower case.
2. Walk the ASCII letters of the name in order. The letter at position
   `i` is written in upper case when bit `i` of the hash is set, and in
   lower case otherwise. Letters past bit 255 stay in lower case.
3. If the result has no upper case letter or no lower case letter, flip
   the case of the last letter.
4. A name with fewer than two letters cannot carry a mark.

Example: `nosuch.tptest` can become `nOsuCH.tPTesT`.

A program on the workstation asks for `nosuch.tptest`, or for another
spelling that a person typed. It does not produce the pattern of this
session for this name, so its query is never taken for a returning
lookup, however many queries arrive for the same name.

The two functions live in `pkg/dnsproxy`, where both sides can use them:

```go
// MarkCase returns name with the letter case that marks a query of the
// session with the given ID. The second result is false when the name
// cannot carry a mark.
func MarkCase(sessionID, name string) (string, bool)

// HasCaseMark tells if name has the letter case that MarkCase gives it.
func HasCaseMark(sessionID, name string) bool
```

### Cluster side

`Resolver` in `pkg/dnsproxy` gets the session ID with each lookup. When
it is set, every candidate name outside the cluster domain is sent with
its mark. Candidates inside the cluster domain are sent as they are: the
cluster's DNS server answers those itself and never forwards them.

The reply carries the name in the marked spelling. The resolver already
returns its records under the name that was asked for, so the caller sees
no difference.

### Root daemon

The DNS server of the root daemon checks each arriving query before it
does anything else with the name:

1. If `dns.recursionCheck` is on and the name has the mark of this
   session, the query is the daemon's own lookup coming back. The answer
   is "not found", at once.
2. Otherwise the query is handled as today.

With that answer the cluster's DNS server finishes its own query, the
cluster side gets "not found" for that candidate, and the first lookup
ends after a few milliseconds.

If the cluster's DNS server can answer the name itself, for example from
a hosts entry or a stub domain, nothing is forwarded and nothing comes
back. The mark then has no effect.

### The request

`LookupRequest` and `DNSRequest` in `rpc/manager` get one more boolean:

```proto
// Send the candidate names outside the cluster domain with the letter
// case that marks them as queries of this session.
bool case_mark = N;
```

The client sets it on every lookup while `dns.recursionCheck` is on. The
session ID is already in both requests.

`cluster_only` stays as it is. It is the exact solution for a name that
belongs to the cluster, and it does not depend on what the DNS servers
between the cluster and the workstation do. The mark covers the names
that `cluster_only` cannot cover.

| Kind of name | `cluster_only` | `case_mark` | Result |
|--------------|----------------|-------------|--------|
| cluster name | set | set | only candidates inside the cluster domain are asked, and nothing is forwarded |
| other name, sent to the cluster by an include suffix | not set | set | all candidates are asked, and a forwarded one is recognized when it comes back |

### When the mark is lost

A DNS server on the way back that changes the letter case would erase
the mark. Some recursive resolvers randomize the case of their upstream
queries. A forwarder in a local setup normally does not.

Without the mark the loop is back. To keep that case bounded, the root
daemon caches a lookup that ended at the lookup timeout, for the same 5 s
as a "not found" answer. Repeats of the name within that time get the
cached failure at once and start no new lookup. The worst case is then
one lookup timeout of 4 s, and no longer two minutes.

This is not a guess about recursion. It only says that a name which just
timed out in the cluster is not tried again for 5 s.

## What changes for a user

- On a local cluster, an unknown name under an include suffix is answered
  "not found" at once. The limit in `docs/reference/config.md` that says
  such a name can still loop goes away.
- On a remote cluster nothing changes. The setting is off there by
  default. If a user turns it on, the cluster's upstream DNS server sees
  mixed-case names for names outside the cluster domain.
- A lookup that times out in the cluster is not tried again for 5 s.
  This holds on every cluster and with every setting.

## Compatibility

| Client | Traffic-manager and traffic-agent | Result |
|--------|-----------------------------------|--------|
| new, setting on | new | the design above |
| new, setting on | old | the field is ignored, and no query is marked. The timeout cache bounds the loop to 4 s |
| old | new | the field is absent, and no query is marked. The old client's own check works as before |

## What I verified, and what I did not

Verified on kind-dev:

- A mixed-case name sent to the cluster's DNS server arrived at the
  Telepresence DNS server with its case intact. The way back there is
  CoreDNS, then Docker's DNS, then the workstation.
- The root daemon still has the name as it arrived when it starts to
  handle a query. It lower-cases the name after that point.

Not verified:

- minikube, k3d, Docker Desktop, Rancher Desktop.
- A workstation that runs macOS or Windows.
- A lookup that goes through a traffic-agent in a pod with a service
  mesh DNS proxy.

I expect the case to survive in these setups, because each hop forwards
the name that it received. The timeout cache covers a setup where it does
not.

## Tests

The regression test is written and fails on this branch today:
`TestDns/ClusterLookup/Test_UnknownNameWithIncludeSuffix`. It connects
with an include suffix, looks up a fresh name under it, and requires "not
found" within 2 s. It also checks in the root daemon's log that the
lookup went to the traffic-manager.

To add:

- The same test through a traffic-agent.
- A regression test for the timeout cache is hard to write against a
  cluster, because it needs a DNS server on the way back that changes the
  case. A unit test for the cache entry of a timed-out lookup covers it,
  and says why.
- Unit tests for `MarkCase` and `HasCaseMark`: names with few letters,
  names with no letters, a name with more than 256 letters, and a name
  whose pattern would be all lower case.

## Decisions

| # | Question | Recommendation |
|---|----------|----------------|
| D1 | Gate the mark by a new boolean `case_mark` in the request, or mark always? | The boolean. A remote cluster then never sends mixed-case names upstream unless the user turns the setting on |
| D2 | Add the timeout cache? | Yes. It is the only protection when the mark is lost, and against an older cluster |
| D3 | Keep `cluster_only`, or let the mark replace it? | Keep it. It does not depend on the DNS servers in between |
| D4 | The answer to a recognized query: "not found" (NXDOMAIN)? | Yes. The cluster's DNS server then ends its query at once. A failure code would make it try again |

## Work items

1. `MarkCase` and `HasCaseMark` in `pkg/dnsproxy`, with unit tests.
2. The field `case_mark` in both requests, generated code, proto review.
3. The resolver marks candidates outside the cluster domain. The
   traffic-manager and the traffic-agent pass the session ID and the
   field.
4. The root daemon recognizes the mark, and sets the field.
5. The root daemon caches a lookup that timed out.
6. The regression test through a traffic-agent.
7. Docs: remove the include-suffix limit from `config.md`. Changelog: no
   new entry, because the loop was never released.
8. Remove this plan in the last commit.
