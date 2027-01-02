# End a lookup whose name comes back from the cluster

Status: draft for review. Nothing in this plan is implemented.

This plan builds on the letter-case mark in `docs/plans/dns-loop-mark/plan.md`,
which is implemented on this branch. It adds two changes to the root daemon.
Nothing changes in the traffic-manager, the traffic-agent, the RPC API or the
Helm chart.

## Goal

A name that does not exist under a DNS include suffix is answered "not found" in
well under a second on a cluster that runs on the workstation. That holds for
every program, whichever way it asks the operating system's resolver.

Today the answer takes 4 to 5 seconds in the most common case.

## The problem

The steps of a lookup today, for a program that asks for `nx.tptest` with
`.tptest` as an include suffix:

1. The program asks the resolver of the operating system for the A and the AAAA
   record. The resolver sends both queries to the root daemon.
2. The root daemon sends the name to the cluster in its marked spelling, for
   example `nX.Tptest.`, and records that spelling as in flight.
3. The traffic-manager asks the cluster's DNS server for the A and the AAAA
   record of the marked name, and waits for both answers.
4. The cluster's DNS server cannot answer. It forwards both queries to the
   workstation, where the resolver routes them to the root daemon again.
5. The root daemon recognizes a query whose name is in flight and answers it
   "not found". The traffic-manager gets its answers, and the lookup ends.

Step 5 fails when the resolver of the operating system holds the returning
query back. Both systemd-resolved and the macOS resolver behave as if they keep
one waiting question for each name and record type, and they ignore letter
case when they compare names. A returning AAAA query is then joined with the
program's own waiting AAAA query and never reaches the root daemon. I see this
from the outside only. I have not read the code of either resolver.

The traffic-manager then waits for an answer that cannot come, until the root
daemon gives up after its lookup timeout of 4 seconds.

| Where | How the program asked | Result today |
|---|---|---|
| Linux, kind | getaddrinfo with the `resolve` name service | not found in 13 ms, both returns recognized |
| Linux, kind | resolver stub, A and AAAA at once | not found after 5 s, no return arrives |
| Linux, kind | resolver stub, A only | the returning AAAA is recognized, the returning A is held back, 5 s |
| macOS, kind on the Mac | `dscacheutil`, AAAA then A | the returning A is recognized after 8 ms, the returning AAAA is held back, 4.0 s |
| macOS, kind on the Mac | Python getaddrinfo, A and AAAA at once | not found after 4.7 s, no return arrives |

There is no loop in any of these rows. The cost is the wait.

Two things are missing:

- In the rows where one return is recognized, the root daemon knows within
  milliseconds that the cluster sends the name back. It still waits for the
  timeout.
- In the rows where no return arrives, the root daemon learns nothing.

## Design

### Part 1: a recognized return ends the lookups that still wait

When the root daemon recognizes a returning query for a marked name, it answers
that query "not found", as it does today. In addition, a lookup of that name
that still waits for the cluster is ended with "not found" as soon as it is
250 milliseconds old. I call those 250 milliseconds the grace period. It is
counted from the moment the lookup was sent.

- A lookup that the cluster answers within the grace period keeps its answer.
- A lookup that is older than the grace period when the return is recognized
  ends at once.
- An ended lookup is an ordinary "not found". It is cached for 5 seconds like
  any other, and it is not counted or logged as a timeout.
- The A and the AAAA query of one name share one cluster lookup. Both end
  together.

The in-flight set that holds the marked spellings today gets one more duty. A
lookup that registers its spelling there gets a signal back, and the set sends
that signal when a return for the spelling is recognized.

### Why a grace period, and not at once

A recognized return proves that the cluster's DNS server forwards the name for
one record type. It does not prove that it forwards every type.

The `hosts` plugin of CoreDNS is the example. minikube uses it with
`fallthrough` for `host.minikube.internal`. CoreDNS answers the A query for
such a name itself, and forwards a TXT or an AAAA query for the same name.
With `.internal` as an include suffix, a return for that name is recognized
while the cluster is about to deliver a good answer.

An answer that the cluster gives by itself needs one reply from the
traffic-manager, which took 30 milliseconds or less in every measurement. The
grace period gives it eight times that.

### Part 2: a held-back probe of another record type

Part 1 needs one return to arrive. Often one does by itself: a program that
asks for one address type, or for one after the other, leaves the other type
free to come back. Part 2 covers the rest.

When the lookup of a marked name has waited 300 milliseconds without an answer,
the root daemon sends a second request for the same marked spelling with
another record type. I call it the probe.

- A lookup that ends within 300 milliseconds sends no probe. That is every
  name that resolves, and every lookup that part 1 has ended.
- The probe asks for the TXT record. When the lookup itself asks for the TXT
  record, the probe asks for the A record.
- The probe goes to the traffic-manager with the existing `LookupDNS` call,
  which takes a record type. No request field is added.
- The answer to the probe is not used. The probe is stopped when the lookup
  ends.
- A name has one probe at a time, also when its A and its AAAA lookup run
  together.

No program is waiting for the TXT record of the name, so the resolver has
nothing to join the returning TXT query with. It reaches the root daemon, which
recognizes the marked spelling. The lookup is older than the grace period by
then, so part 1 ends it at once.

The steps with both parts, for the same program as above:

1. As before: the root daemon gets the A and the AAAA query and sends the
   lookup for `nX.Tptest.` to the cluster.
2. The cluster's DNS server forwards the A and the AAAA query to the
   workstation. The resolver holds both back.
3. After 300 milliseconds the root daemon sends the TXT probe.
4. The cluster's DNS server forwards the TXT query. The resolver delivers it.
5. The root daemon recognizes it, answers "not found" and ends the waiting
   lookup. The program gets "not found" after about 0.35 seconds.

| What the program has waiting | What ends the lookup | Not found after |
|---|---|---|
| One address type | the other type returns, part 1 | 0.25 s |
| A and AAAA | the probe returns, part 1 | about 0.35 s |

### What stays as it is

- The kind of name decides what is sent. A cluster name goes out with
  `cluster_only` and gets neither a mark nor a probe.
- The letter-case mark decides which returning query is the root daemon's own.
- The cache of a timed-out lookup stays as the last line of defense. It covers
  the cases in "When no return arrives" below.

### When no return arrives

The probe can fail to come back although the name loops:

- A DNS server on the way back changes the letter case. This is the known
  limit of the mark.
- A DNS server on the way back does not pass TXT queries on.
- A program has its own TXT query for the same name waiting at that moment.

The lookup then ends with the lookup timeout, as it does today, and the answer
is cached for 5 seconds.

## What changes for a user

- On a local cluster, a name that does not exist under an include suffix is
  "not found" after 0.25 to 0.35 seconds, where it took 4 to 5 seconds.
- A name under an include suffix that the cluster resolves is as fast as
  today.
- The second limit in the reference text of `dns.recursionCheck`, the wait of
  about five seconds, is removed again.

## Cost

A lookup that is answered within 300 milliseconds costs nothing extra. That is
the normal case.

A lookup of a name under an include suffix that takes longer costs one more
call to the traffic-manager and one more query to the cluster's DNS server.
That happens for a name that loops, and for a cluster that is slow to answer.
In the second case the TXT query is answered by whoever answers the lookup,
and nothing uses the answer.

## What I verified, and what I did not

Verified on 2027-01-02 with the branch client at `7edc3265b`:

| What | Result |
|---|---|
| Linux, kind: TXT query for an unknown name under the include suffix, sent straight to the root daemon | the cluster's TXT query came back and was recognized, 10 and 42 ms |
| macOS, kind on the Mac: the same | it came back and was recognized, 27 and 29 ms |
| Linux, kind: a program's A and AAAA queries wait at the resolver stub, then the cluster's DNS server is asked for the TXT record of the marked name | the TXT query reached the root daemon and was recognized, twice |
| macOS, kind on the Mac: a program waits in getaddrinfo, then the cluster's DNS server is asked for the TXT or the SRV record of the marked name | both reached the root daemon and were recognized |
| Linux, kind: SRV, NS, CNAME and MX queries for an unknown name under the include suffix, sent straight to the root daemon | each came back and was recognized, 9 to 14 ms |
| macOS: a recognized return for one type while the other type is held back | the lookup still waited 4.0 s, which is what part 1 removes |
| Cluster-side hosts file lookup | ignores letter case, so a marked name finds a `hostAliases` entry |

Not verified:

- Part 1 and part 2 as code. Nothing is built.
- Windows with a cluster on the same machine. The Windows VM has no local
  cluster.
- k3d, minikube and Docker Desktop's own Kubernetes as the local cluster. CI
  runs minikube and will cover it once the tests below are in.
- The `hosts` plugin case from "Why a grace period". I read its behavior from
  memory of its documentation. A unit test covers the rule. A cluster test
  would need a changed CoreDNS configuration.

## Tests

Regression tests in `regression_test/suites/dns/cluster_lookup.go`:

- `Test_UnknownNameWithIncludeSuffix` and
   `Test_UnknownNameWithIncludeSuffixViaTrafficAgent` go back to the 2 second
   limit of the other unknown-name tests. On the CI runner the Go resolver asks
   the resolver stub for both types at once, which is the case where no return
   arrives today. There the tests fail without this change (5 s) and pass with
   it. The same run is possible locally with `GODEBUG=netdns=go`.

Unit tests, in the root daemon's DNS package, because a cluster cannot be made
to hit the timing on purpose:

1. A return is recognized early: the lookup ends with "not found" when the
   grace period is over, is cached as an ordinary "not found", and no probe is
   sent.
2. A lookup that is answered inside the grace period keeps its answer although
   a return was recognized.
3. No return arrives: the probe is sent after 300 milliseconds, and the lookup
   ends at once when the probe's return is recognized.
4. A lookup that is answered within 300 milliseconds sends no probe.

## Alternatives that I do not recommend

| Alternative | Why not |
|---|---|
| End the waiting lookups at once, without a grace period | A name that the cluster's DNS server answers for one record type only would sometimes be "not found", depending on which reply is first. |
| Let the traffic-manager stop when either address query says "not found" | It changes every lookup, not only the looping ones, and it has the same race for a name with one record type. It also needs the new traffic-manager. |
| HINFO as the probe type | No program ever waits for it, but I have no evidence that Docker Desktop's DNS passes it on. TXT is verified on both systems. |
| Send the probe together with the lookup | Every lookup of a name under an include suffix would pay for it, also the ones that resolve. It would save 0.1 seconds in the case where both address types wait. |
| One probe for each include suffix at connect | It is a sample taken once. This plan decides for each name when it is looked up. |

## Decisions

| Nr | Question | My recommendation |
|---|---|---|
| D1 | Which record type does the probe use? | Open: TXT as written above, or SRV. Both are verified. No program asks SRV for a plain host name, and an SRV answer for a real name is empty where a TXT answer can be large. I lean to SRV, and A when the lookup itself is SRV. |
| D2 | Grace period, counted from the start of the lookup | 250 ms. The alternative is to end at once and accept the limit in the first row above. |
| D3 | When is the probe sent? | Decided by Thomas: held back 300 ms, and not sent when the lookup has ended by then |
| D4 | Does this go into #4452 or into a pull request of its own? | Into #4452. It removes the wait that #4452 documents as a limit. |

## Work items

1. In-flight set: a registered lookup gets a signal when a return for its
   spelling is recognized. `ServeDNS` sends it.
2. Cluster lookup in the root daemon: after the signal, and not before the
   lookup is 250 ms old, end the lookup with "not found" and no error.
3. The probe: send it when the lookup of a marked name is 300 ms old, one at a
   time for each name, stop it when the lookup ends. It does not count in the lookup
   statistics, and a stopped probe logs nothing above debug level.
4. Unit tests 1 to 4.
5. Regression tests: the 2 second limit for the two include suffix tests.
6. Reference text of `dns.recursionCheck`: remove the second limit. Pull
   request text: describe the probe.
7. Run the `TestDns` area on kind-dev on both resolver paths, and the loop
   measurement on the Mac's kind cluster.
8. Remove this plan and `docs/plans/dns-loop-mark/` in the last commit.
