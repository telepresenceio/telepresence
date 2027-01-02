# Recognize a lookup that comes back from the cluster

Status: approved on 2027-01-02 with the decisions at the end. The
regression test that shows the problem is written. The rest is being
implemented.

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

The root daemon marks its lookup in the letter case of the name, and
recognizes the mark when the query comes back. The change is in the root
daemon only.

DNS names are compared without regard to case, but the case is passed on
unchanged. A DNS server that forwards a query sends the name as it got
it. The name is the one field that every hop has to copy. The query ID
and DNS options are not: a resolver that builds its own upstream query
sets a new ID and drops the options.

### The mark

The mark is a pattern of upper and lower case over the letters of the
name. It is computed from the name in lower case and a random key that
the DNS server of the root daemon creates when it starts. Nothing outside
the root daemon knows the key.

1. Compute SHA-256 over the key and the fully qualified name in lower
   case.
2. Walk the ASCII letters of the name in order. The letter at position
   `i` is written in upper case when bit `i` of the hash is set, and in
   lower case otherwise. Letters past bit 255 stay in lower case.
3. If the result has no upper case letter or no lower case letter, flip
   the case of the last letter.
4. A name with fewer than two letters cannot carry a mark.

Example: `nosuch.tptest` can become `nOsuCH.tPTesT`.

A program on the workstation asks for `nosuch.tptest`, or for another
spelling that a person typed. It does not produce this pattern for this
name, so its query is never taken for a returning lookup, however many
queries arrive for the same name.

### Sending a lookup

When `dns.recursionCheck` is on and the name is not a cluster name, the
root daemon sends the name to the cluster with its mark. A cluster name
is sent as it is, with `cluster_only` set: the cluster's DNS server
answers those itself and never forwards them.

The records in the answer carry the marked spelling. The root daemon
puts the name that was asked for back before it caches and answers.

The traffic-manager and the traffic-agent do not change. They already
pass the name to the cluster's DNS server in the case that they got it.
No field is added to the lookup request.

### Recognizing a lookup that comes back

The DNS server of the root daemon checks each arriving query before it
does anything else with the name:

1. If `dns.recursionCheck` is on and the name has the mark, the query is
   the daemon's own lookup coming back. The answer is "not found", at
   once.
2. Otherwise the query is handled as today.

With that answer the cluster's DNS server finishes its own query, the
cluster side gets "not found" for that name, and the first lookup ends
after a few milliseconds.

If the cluster's DNS server can answer the name itself, for example from
a hosts entry or a stub domain, nothing is forwarded and nothing comes
back. The mark then has no effect.

| Kind of name | `cluster_only` | Marked | Result |
|--------------|----------------|--------|--------|
| cluster name | set | no | only candidates inside the cluster domain are asked, and nothing is forwarded |
| other name, sent to the cluster by an include suffix | not set | yes | all candidates are asked, and the name is recognized when it comes back |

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

The mark needs nothing from the cluster side except that the name keeps
its case. A traffic-manager or traffic-agent of this version does that.
I have not checked an older one. If an older one changes the case, the
timeout cache bounds the loop to 4 s.

## What I verified, and what I did not

Verified on kind-dev:

- A mixed-case name sent to the cluster's DNS server arrived at the
  Telepresence DNS server with its case intact. The way back there is
  CoreDNS, then Docker's DNS, then the workstation.
- The root daemon still has the name as it arrived when it starts to
  handle a query. It lower-cases the name after that point.
- The lookup code of the traffic-manager and the traffic-agent on this
  branch does not change the case of the name.

Not verified:

- minikube, k3d, Docker Desktop, Rancher Desktop.
- A workstation that runs macOS or Windows.
- A lookup that goes through a traffic-agent in a pod with a service
  mesh DNS proxy.

I expect the case to survive in these setups, because each hop forwards
the name that it received. The timeout cache covers a setup where it does
not.

## Tests

The regression test is written and fails on this branch without the
change: `TestDns/ClusterLookup/Test_UnknownNameWithIncludeSuffix`. It
connects with an include suffix, looks up a fresh name under it, and
requires "not found" within 2 s. It also checks in the root daemon's log
that the lookup went to the traffic-manager.

To add:

- The same test through a traffic-agent.
- A regression test for the timeout cache is hard to write against a
  cluster, because it needs a DNS server on the way back that changes the
  case. A unit test for the cache entry of a timed-out lookup covers it,
  and says why.
- Unit tests for the mark: names with few letters, names with no letters,
  a name with more than 256 letters, and a name whose pattern would be
  all lower case.

## Decisions

| # | Question | Decision |
|---|----------|----------|
| D1 | Who adds the mark, and is a new field needed in the request? | The client adds the mark when `dns.recursionCheck` is set. No new field |
| D2 | Add the timeout cache? | Yes |
| D3 | Keep `cluster_only`, or let the mark replace it? | Keep it |
| D4 | The answer to a recognized query: "not found" (NXDOMAIN)? | Yes |

## Work items

1. The mark and its check in the root daemon's DNS package, with unit
   tests.
2. The root daemon marks the names that are not cluster names, and puts
   the asked name back in the answer.
3. The root daemon recognizes the mark on an arriving query.
4. The root daemon caches a lookup that timed out.
5. The regression test through a traffic-agent.
6. Docs: remove the include-suffix limit from `config.md`. Changelog: no
   new entry, because the loop was never released.
7. Remove this plan in the last commit.
