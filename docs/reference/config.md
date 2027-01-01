
---
title: Laptop-side configuration
---
# Laptop-side configuration

There are a number of configuration values that can be tweaked to change how Telepresence behaves.
These can be set in three ways: globally, by a platform engineer with powers to deploy the Telepresence Traffic Manager, or locally by any user, either in the Telepresence configuration file `config.yml`, or as a Telepresence extension the Kubernetes configuration.
One important exception is the configuration of the of the traffic manager namespace, which, if it's different from the default of `ambassador`, [must be set](#manager) locally to be able to connect.

## Global Configuration

Global configuration is set at the Traffic Manager level and applies to any user connecting to that Traffic Manager.
To set it, simply pass in a `client` dictionary to the `telepresence helm install` command, with any config values you wish to set.

The `client` config supports values for [cluster](#cluster), [dns](#dns), [docker](#docker), [grpc](#grpc), [helm](#helm), [intercept](#intercept), [images](#images), [logLevels](#log-levels), [nodeAgent](#node-agent), [routing](#routing), [timeouts](#timeouts), and [usage](#usage).

Here is an example configuration to show you the conventions of how Telepresence is configured:
**note: This config shouldn't be used verbatim, since the registry `privateRepo` used doesn't exist**

```yaml
client:
  timeouts:
    helm: 1m
    intercept: 10s
  logLevels:
    userDaemon: debug
  images:
    registry: privateRepo # This overrides the default ghcr.io/telepresenceio registry
    agentImage: tel2:$version$ # This overrides the agent image to inject when attaching to a workload
  grpc:
    maxReceiveSize: 10Mi
  dns:
    includeSuffixes: [.private]
    excludeSuffixes: [.se, .com, .io, .net, .org, .ru]
    lookupTimeout: 30s
  routing:
    alsoProxySubnets:
      - 1.2.3.4/32
    neverProxySubnets:
      - 1.2.3.4/32
```

### Cluster
Values for `client.cluster` controls aspects on how client's connection to the traffic-manager.

| Field                     | Description                                                                           | Type                                        | Default         |
|---------------------------|---------------------------------------------------------------------------------------|---------------------------------------------|-----------------|
| `defaultManagerNamespace` | The default namespace where the Traffic Manager will be installed.                    | [string][yaml-str]                          | ambassador      |
| `mappedNamespaces`        | Namespaces that will be mapped by default.                                            | [sequence][yaml-seq] of [strings][yaml-str] | `[]`            |
| `agentPortForward`        | Let telepresence-client use port-forwards directly to agents                          | [boolean][yaml-bool]                        | `true`          |
| `forceSPDY`               | Use SPDY instead of WebSockets for port-forwards to the cluster                       | [boolean][yaml-bool]                        | `false`         |
| `managerAddress`          | Address of an [external endpoint](external-endpoint.md) to dial the Traffic Manager on, instead of using a port-forward, e.g. `tls://tm.example.com:443` | [string][yaml-str] | (unset) |
| `managerServerCA`         | CA that the `managerAddress` server certificate must be signed by: a PEM block, a base64-encoded PEM block, or the path of a file containing one. When unset, the system trust roots are used | [string][yaml-str] | (unset) |

> [!CAUTION]
> Setting `agentPortForward` to `false` disables all direct communication between the client and
> the traffic-agents. This is the only channel used both for routing intercepted traffic back to
> the workstation and for serving volume mounts, so with it disabled **every type of attachment
> (intercept, replace, and ingest) is unavailable**; attempting one fails immediately with an
> explanatory error. Only plain cluster access (DNS resolution and outbound connections to cluster
> services) keeps working, which makes `false` meaningful only when Telepresence is used purely as
> a VPN.

With `agentPortForward` left at its default `true`, whether a given namespace actually gets a
direct channel to its agents is decided per namespace, the first time an agent there is dialed,
not up front when connecting. There is no manager relay for agent traffic: a client without
`pods/portforward` in that namespace has its first direct dial refused, and needs the
[QUIC transport](quic-transport.md) instead, which doesn't depend on that permission. Without
either, an attachment (intercept, replace, or ingest) in that namespace fails immediately with a
clear error.

### Docker
Values for the `client.docker` provides docker specific options.

| Field            | Description                                                                           | Type                  | Default         |
|------------------|---------------------------------------------------------------------------------------|-----------------------|-----------------|
| `addHostGateway` | Add `--add-host <hostGateway>:host-gateway` when starting the daemon in docker        | [boolean][yaml-bool]  | `true` on linux |
| `hostGateway`    | Host name that the daemon container uses to reach the host. A value other than the default is always added with `--add-host` | [string][yaml-str] | `host.docker.internal` |
| `telemount`      | Configuration of the image containing the telemount Docker volume plugin              | Image                 |                 |
| `teleroute`      | Configuration of the image containing the teleroute Docker network plugin             | Image                 |                 |
| `enableIPv4`     | Enable support for IPv4 networking                                                    | [boolean][yaml-bool]  | `true`          |
| `enableIPv6`     | Enable support for IPv6 networking                                                    | [boolean][yaml-bool]  | `true`          |

#### Image

The Image objects for `client.docker.telemount` and `client.docker.teleroute` provides information on how to download the
image from a registry.

The repositoryAPI must be capable of listing available tags if the tag is set to an empty string. The `ghcr.io/v2` API
does not support this for anonymous users, hence the default tags.

| Field         | Description                                      | Type               | Default               |
|---------------|--------------------------------------------------|--------------------|-----------------------|
| `registryAPI` | The URL used when connecting to the registry API | [string][yaml-str] | `ghcr.io/v2`          |
| `registry`    | The name of the registry                         | [string][yaml-str] | `ghcr.io`             |
| `namespace`   | The namespace of the component                   | [string][yaml-str] | `telepresenceio`      |
| `repository`  | The name of the component registry               | [string][yaml-str] | `telemount/teleroute` |
| `tag`         | The component tag                                | [string][yaml-str] | `0.3.2/0.5.0`         |

### DNS

The `client.dns` configuration offers options for configuring the DNS resolution behavior in a client application or system. Here is a summary of the available fields:

The fields for `client.dns` are: `localAddresses`, `excludeSuffixes`, `includeSuffixes`, and `lookupTimeout`.

| Field              | Description                                                                                                                                                         | Type                                        | Default                                            |
|--------------------|---------------------------------------------------------------------------------------------------------------------------------------------------------------------|---------------------------------------------|----------------------------------------------------|
| `localAddresses`   | Addresses of local DNS servers. This entry is only used on Linux systems that are not configured to use systemd-resolved.                                          | [sequence][yaml-seq] of address:port values | first `nameserver` mentioned in `/etc/resolv.conf` |
| `excludeSuffixes`  | Suffixes for which the DNS resolver will always fail (or fallback in case of the overriding resolver). Can be globally configured in the Helm chart.                | [sequence][yaml-seq] of [strings][yaml-str] | `[".com", ".io", ".net", ".org", ".ru"]`          |
| `includeSuffixes`  | Suffixes for which the DNS resolver will always attempt to do a lookup.  Includes have higher priority than excludes. Can be globally configured in the Helm chart. | [sequence][yaml-seq] of [strings][yaml-str] | `[]`                                               |
| `excludes`         | Names to be excluded by the DNS resolver                                                                                                                            | `[]`                                        |                                                    |
| `mappings`         | Names to be resolved to other names (CNAME records) or to explicit IP addresses                                                                                     | `[]`                                        |                                                    |
| `lookupTimeout`    | Maximum time to wait for a cluster side host lookup.                                                                                                                | [duration][go-duration] [string][yaml-str]  | 4 seconds                                          |
| `recursionCheck`   | Resolve names that belong to the cluster only inside the cluster domain. Prevents DNS loops on local clusters. Can be globally configured in the Helm chart.        | boolean                                     | false                                              |
| `useComplexLookup` | Disable use of simplified but efficient A and AAAA lookups.                                                                                                         | [boolean][yaml-bool]                        | `false`                                            |

Here is an example values.yaml:
```yaml
client:
  dns:
    includeSuffixes: [.private]
    excludeSuffixes: [.se, .com, .io, .net, .org, .ru]
    localAddresses: [172.12.0.53:53]
    lookupTimeout: 30s
```

#### Mappings

Allows you to map hostnames to aliases or to IP addresses. This is useful when you want to use an alternative name for a service in the cluster, or when you want the DNS resolver to map a name to an IP address of your choice.

In the given cluster, the service named `postgres` is located within a separate namespace titled `big-data`, and it's referred to as `psql` :

```yaml
dns:
  mappings:
    - name: postgres
      aliasFor: psql.big-data
    - name: my.own.domain
      aliasFor: 192.168.0.15
```

#### Exclude

Lists service names to be excluded from the Telepresence DNS server. This is useful when you want your application to interact with a local service instead of a cluster service. In this example, "redis" will not be resolved by the cluster, but locally.

```yaml
dns:
  excludes:
    - redis
```

#### recursionCheck

The `recursionCheck` prevents a DNS loop when the cluster runs on the workstation, as with Kind, minikube, k3d or Docker Desktop. Without it, the scenario is as follows:

1. A request to resolve a name arrives to the Telepresence DNS server.
2. Telepresence sends this request to the cluster, where a `traffic-agent` or the `traffic-manager` resolves it with the DNS search list of its pod.
3. The cluster's DNS server is unable to resolve the name outside the cluster domain, and forwards it to its upstream server, which is the workstation.
4. The workstation sends the request to the Telepresence DNS server, and the scenario starts over.
5. The original DNS request times out.

When `recursionCheck` is `true`, the client marks the lookup of a name that belongs to the cluster: a single label name, a name that ends with a namespace of the connection, and a name in the cluster domain. The cluster side then tries such a name only inside the cluster domain, so step 3 never happens, and a name that does not exist gets a "not found" answer at once.

The setting has two limits:

- A name that matches `includeSuffixes` is not marked, because it is meant to be resolved outside the cluster. On a local cluster, such a name can still loop.
- A name that belongs to the cluster is no longer resolved by the upstream server of the cluster's DNS. A short name that only the search domain of the cluster's nodes can answer will therefore not resolve.

A client of version 2.37.0 or later only marks the lookup, and the `traffic-manager` or `traffic-agent` acts on the mark. Both must be of version 2.37.0 or later. An older one ignores the mark and resolves the name as before, so the setting then has no effect. A `traffic-agent` that was started by an older `traffic-manager` must be restarted after the upgrade before it honors the mark.

A client older than 2.37.0 detects the loop by itself, and the setting works there with any version in the cluster.

The default is `false`. The Helm chart sets it to `true` for all clients when the [route controller](route-controller.md#enabling-the-route-controller) is enabled and `client.dns.recursionCheck` is not set in the chart's values. A client cannot turn off a value that the chart turned on. Set `client.dns.recursionCheck=false` in the chart instead.

### Helm
The `client.helm` object contains options for the `telepresence helm` commands

| Field       | Description                                                                                                  | Type               | Default                                         |
|-------------|--------------------------------------------------------------------------------------------------------------|--------------------|-------------------------------------------------|
| `chartURL`  | The URL used when downloading the Telepresence Helm chart when the version differs from the embedded version | [string][yaml-str] | `oci://ghcr.io/telepresenceio/telepresence-oss` |

### Grpc

All traffic to and from the cluster is tunneled via gRPC over a kubernetes port-forward connection.

| Field                | Description                                                                                         | Type                    | Default  |
|----------------------|-----------------------------------------------------------------------------------------------------|-------------------------|----------|
| `maxReceiveSize`     | Max size of a gRPC message.                                                                         | [quantity][quantity]    | `4Mi`    |
| `pingInterval`       | Interval between the pings that keep the client's session with the Traffic Manager alive           | [duration][go-duration] | `1m`     |
| `watchRetryInterval` | Time to wait before retrying a watch stream from the Traffic Manager that ended with an error       | [duration][go-duration] | `10s`    |
| `daemonPort`         | Port of the user daemon inside the container when connecting with `--docker`                        | [int][yaml-int]         | `4038`   |
| `teleroutePort`      | Port that the teleroute Docker network plugin connects to inside the daemon container               | [int][yaml-int]         | `4039`   |

The time that the Traffic Manager and the Traffic Agents keep an idle client connection alive is not a client setting.
Set it with the Helm chart value `grpc.connectionTTL`.

### Images
Values for `client.images` are strings. These values affect the objects that are deployed in the cluster,
so it's important to ensure users have the same configuration.

These are the valid fields for the `client.images` key:

| Field         | Description                                                                              | Type                                           | Default                             |
|---------------|------------------------------------------------------------------------------------------|------------------------------------------------|-------------------------------------|
| `registry`    | Docker registry to be used for installing the Traffic Manager and default Traffic Agent. | Docker registry name [string][yaml-str]        | `ghcr.io/telepresenceio`            |
| `agentImage`  | `$registry/$imageName:$imageTag` to use when installing the Traffic Agent.               | qualified Docker image name [string][yaml-str] | (unset)                             |
| `webhookRegistry` | Docker registry of the Traffic Agent image when installing the Traffic Manager. Defaults to the registry of `agentImage` | Docker registry name [string][yaml-str] | (unset) |
| `clientImage` | `$registry/$imageName:$imageTag` to use locally when connecting with `--docker`.         | qualified Docker image name [string][yaml-str] | `$registry/telepresence:$version`   |

### Intercept

The `intercept` controls applies to how Telepresence will intercept the communications to replaced containers and intercepted services.

| Field         | Description                                                                                                           | Type                 | Default    |
|---------------|-----------------------------------------------------------------------------------------------------------------------|----------------------|------------|
| `defaultPort` | controls which port is selected when no `--port` flag is given to the `telepresence intercept` command. When unset, the port of the targeted container is used | [int][yaml-int]      | (unset)    |
| `useFtp`      | Use fuseftp instead of sshfs when mounting remote file systems                                                        | [boolean][yaml-bool] | false      |
| `localShortcut` | Connect local traffic to destinations covered by the client's own intercepts directly to the local intercept handler instead of tunneling to the cluster | [boolean][yaml-bool] | true       |
| `localShortcutIsGlobal` | Apply the local shortcut to all intercepts, including those with header or path filters                      | [boolean][yaml-bool] | true       |
| `mountsRoot`  | Directory that will be used as the root for all automatically generated mount directories (not applicable on windows) | [string][yaml-str]   | env:TMPDIR |
| `mountCompletionDelay` | Time to wait for remote mounts to complete before starting a container that uses them, e.g. with `telepresence intercept --docker-run` | [duration][go-duration] | `300ms` |
| `sshfsPath`   | Path of the sshfs executable (the `sshfs-win` launcher on Windows). When unset, `sshfs` is found on `PATH`; on Windows, `sshfs-win` is found on `PATH` or in SSHFS-Win's installation directory under Program Files | [string][yaml-str]   |            |

#### Local shortcut

The `localShortcut` setting controls a shortcut for the client's own intercepts: when a
locally running process dials a cluster destination that is covered by one of the client's
active intercepts, the root daemon connects directly to that intercept's local handler
instead of sending the traffic to the cluster only to have it arrive back at the
workstation. This is particularly useful when several services that call each other are
intercepted on the same workstation.

The shortcut is made when a TCP or UDP connection is established, so it cannot take HTTP
header or path filters into account. This poses a dilemma for filtered intercepts: either
the shortcut serves _all_ local traffic to the intercepted destination, including requests
that the filters would have kept in the cluster, or no shortcut is made at all and traffic
to filtered intercepts always takes the round trip through the cluster. The
`localShortcutIsGlobal` setting resolves this dilemma. It defaults to `true` on the
assumption that filters exist to limit how an intercept impacts other users of the
cluster, not the developer's own traffic. Set it to `false` when local traffic must honor
the filters exactly.

### Node Agent

The `nodeAgent` controls the client-side default for node-hosted traffic-agent mode, used by `telepresence intercept`, `telepresence wiretap`, and `telepresence ingest`.

| Field     | Description                                                                                                                                                              | Type                 | Default |
|-----------|---------------------------------------------------------------------------------------------------------------------------------------------------------------------------|----------------------|---------|
| `enabled` | Makes `telepresence intercept`, `wiretap`, and `ingest` behave as if `--node-agent` was given, unless the flag is passed explicitly. Can be globally configured in the Helm chart. | [boolean][yaml-bool] | false   |

### Log Levels

Values for the `client.logLevels` fields are one of the following strings,
case-insensitive:

- `trace`
- `debug`
- `info`
- `warning` or `warn`
- `error`

For whichever log-level you select, you will get logs labeled with that level and of higher severity.
(e.g. if you use `info`, you will also get logs labeled `error`. You will NOT get logs labeled `debug`.

These are the valid fields for the `client.logLevels` key:

| Field            | Description                                                                             | Type                                        | Default |
|------------------|-----------------------------------------------------------------------------------------|---------------------------------------------|---------|
| `userDaemon`     | Logging level to be used by the User Daemon (logs to connector.log)                     | [loglevel][slog-level] [string][yaml-str]   | info    |
| `rootDaemon`     | Logging level to be used for the Root Daemon (logs to daemon.log)                       | [loglevel][slog-level] [string][yaml-str] | info    |
| `kubeAuthDaemon` | Logging level to be used by the Kubernetes Authentication Daemon (logs to kubeauth.log) | [loglevel][slog-level] [string][yaml-str] | info    |
| `cli`            | Logging level to be used by the CLI frontend (logs to cli.log)                          | [loglevel][slog-level] [string][yaml-str] | info    |

### Routing

#### AlsoProxySubnets

When using `alsoProxySubnets`, you provide a list of subnets to be added to the TUN device.
All connections to addresses that the subnet spans will be dispatched to the cluster

Here is an example values.yaml for the subnet `1.2.3.4/32`:
```yaml
client:
  routing:
    alsoProxySubnets:
      - 1.2.3.4/32
```

#### NeverProxySubnets

When using `neverProxySubnets` you provide a list of subnets. These will never be routed via the TUN device,
even if they fall within the subnets (pod or service) for the cluster. Instead, whatever route they have before
telepresence connects is the route they will keep.

A workload whose pod address is covered by a never-proxy subnet can't be intercepted, replaced or ingested, because
the client has no route to that pod through Telepresence. The attempt fails with an error that names the address and the
subnet. An `alsoProxySubnets` entry inside the never-proxy subnet that contains the pod's address lifts the restriction.

Telepresence also adds runtime never-proxy routes for local DNS server IPs when they fall inside a subnet that
Telepresence is about to route. This prevents excluded DNS lookups from being sent into the cluster when the
workstation's resolver is on a network that overlaps with a pod, service, or also-proxied subnet.

Here is an example kubeconfig for the subnet `1.2.3.4/32`:

```yaml
client:
  routing:
    neverProxySubnets:
      - 1.2.3.4/32
```

#### Using AlsoProxy together with NeverProxy

Never proxy and also proxy are implemented as routing rules, meaning that when the two conflict, regular routing routes apply.
Usually this means that the most specific route will win.

So, for example, if an `alsoProxySubnets` subnet falls within a broader `neverProxySubnets` subnet:

```yaml
neverProxySubnets: [10.0.0.0/16]
alsoProxySubnets: [10.0.5.0/24]
```

Then the specific `alsoProxySubnets` of `10.0.5.0/24` will be proxied by the TUN device, whereas the rest of `10.0.0.0/16` will not.

Conversely, if a `neverProxySubnets` subnet is inside a larger `alsoProxySubnets` subnet:

```yaml
alsoProxySubnets: [10.0.0.0/16]
neverProxySubnets: [10.0.5.0/24]
```

Then all of the `alsoProxySubnets` of `10.0.0.0/16` will be proxied, with the exception of the specific `neverProxySubnets` of `10.0.5.0/24`

These are the valid fields for the `client.routing` key:

| Field                     | Description                                                                            | Type                    | Default            |
|---------------------------|----------------------------------------------------------------------------------------|-------------------------|--------------------|
| `alsoProxySubnets`        | Proxy these subnets in addition to the service and pod subnets                         | [CIDR][cidr]            |                    |
| `neverProxySubnets`       | Do not proxy these subnets                                                             | [CIDR][cidr]            |                    |
| `allowConflictingSubnets` | Give Telepresence precedence when these subnets conflict with other network interfaces | [CIDR][cidr]            |                    |
| `virtualSubnet`           | The CIDR to use when generating virtual IPs                                            | [CIDR][cidr]            | platform dependent |
| `autoResolveConflicts`    | Auto resolve conflicts using a virtual subnet                                          | [bool][yaml-bool]       | true               |


### Timeouts

Values for `client.timeouts` are all durations either as a number of seconds
or as a string with a unit suffix of `ms`, `s`, `m`, or `h`.  Strings
can be fractional (`1.5h`) or combined (`2h45m`).

These are the valid fields for the `timeouts` key:

| Field                   | Description                                                                        | Type                                                                                                    | Default         |
|-------------------------|------------------------------------------------------------------------------------|---------------------------------------------------------------------------------------------------------|-----------------|
| `clusterConnect`        | Waiting for cluster to be connected                                                | [int][yaml-int] or [float][yaml-float] number of seconds, or [duration][go-duration] [string][yaml-str] | 20 seconds      |
| `connectivityCheck`     | Timeout used when checking if cluster is already proxied on the workstation        | [int][yaml-int] or [float][yaml-float] number of seconds, or [duration][go-duration] [string][yaml-str] | 500 ms (max 5s) |
| `containerShutdown`     | Grace period for a container that Telepresence stops, such as a `--docker-run` handler, before it is killed. Zero uses Docker's default | [int][yaml-int] or [float][yaml-float] number of seconds, or [duration][go-duration] [string][yaml-str] | 0 |
| `endpointDial`          | Waiting for a Dial to a service for which the IP is known                          | [int][yaml-int] or [float][yaml-float] number of seconds, or [duration][go-duration] [string][yaml-str] | 15 seconds      |
| `ftpReadWrite`          | Read and write timeout of the FTP client used for remote mounts when `intercept.useFtp` is `true` | [int][yaml-int] or [float][yaml-float] number of seconds, or [duration][go-duration] [string][yaml-str] | 1 minute |
| `roundtripLatency`      | How much to add  to the endpointDial timeout when establishing a remote connection | [int][yaml-int] or [float][yaml-float] number of seconds, or [duration][go-duration] [string][yaml-str] | 2 seconds       |
| `interceptEndpointDial` | Waiting for a Dial to the local endpoint of an intercept                           | [int][yaml-int] or [float][yaml-float] number of seconds, or [duration][go-duration] [string][yaml-str] | 15 seconds      |
| `intercept`             | Waiting for an intercept to become active                                          | [int][yaml-int] or [float][yaml-float] number of seconds, or [duration][go-duration] [string][yaml-str] | 30 seconds      |
| `proxyDial`             | Waiting for an outbound connection to be established                               | [int][yaml-int] or [float][yaml-float] number of seconds, or [duration][go-duration] [string][yaml-str] | 5 seconds       |
| `trafficAgentConnect`   | Waiting for a direct connection to a Traffic Agent pod                             | [int][yaml-int] or [float][yaml-float] number of seconds, or [duration][go-duration] [string][yaml-str] | 15 seconds      |
| `trafficManagerConnect` | Waiting for the Traffic Manager API to connect for port forwards                   | [int][yaml-int] or [float][yaml-float] number of seconds, or [duration][go-duration] [string][yaml-str] | 60 seconds      |
| `trafficManagerAPI`     | Waiting for connection to the gPRC API after `trafficManagerConnect` is successful | [int][yaml-int] or [float][yaml-float] number of seconds, or [duration][go-duration] [string][yaml-str] | 15 seconds      |
| `helm`                  | Waiting for Helm operations (e.g. `install`) on the Traffic Manager                | [int][yaml-int] or [float][yaml-float] number of seconds, or [duration][go-duration] [string][yaml-str] | 30 seconds      |

### Usage

Telepresence is an open-source project without conventional customers, so
anonymous usage data is the only signal we have for what to prioritize —
without it the community is flying blind. Reports are emitted from the
CLI/user-daemon and the traffic-manager.

**What a report contains.** Exactly five pieces of information:

  1. An installation UUID generated locally — on the client this is the same
     UUID Telepresence has used in its diagnostics directory for years; in
     the traffic-manager it is a fresh UUID kept in a `traffic-manager-install`
     ConfigMap so the value is stable across pod restarts.
  2. The host OS and CPU architecture (e.g. `darwin/arm64`).
  3. The Telepresence binary version (e.g. `v2.29.0`).
  4. A code-defined topic such as `cmd.connect`, `cmd.list`, `manager.boot`,
     or `session.end`.
  5. A small key/value map of safe-listed entries — flag names that were
     passed to the command, session duration, and rootd-side counters
     (outbound tunnels / outbound tunnel errors / incoming dials / incoming
     dial errors).

The `manager.boot` report includes `nodeagent.enabled`, `injector.enabled`,
and `authentication.mode` (`disabled`, `permissive`, or `enforcing`; the default is `enforcing`). The mode
is the configured policy; no credentials or authenticated identities are sent.

Reports **never** contain cluster, namespace, workload, hostname, IP address,
intercept header, or any user-provided string. The full set of keys the
collector can ever receive is enumerated in the source under
`pkg/usg/cobra.go` and the `Add*` methods of `pkg/usg/report.go`.

**Where it goes.** The default `collectorAddress` is `usg.tada.se:443`, run by
the Telepresence maintainers. The traffic-manager dials the same collector
unless the chart's `usage.collectorAddress` overrides it. Reports are
aggregated for prioritization of future development and not redistributed.

**How to opt out.** Three independent mechanisms, any one of which is enough:

  1. **Marker file** — drop an empty `usage-opt-out` file alongside the
     system-wide `config.yml`. The platform installers manage this file
     from their UI; admins can drop it by hand (`sudo touch
     /etc/telepresence/usage-opt-out` on Linux, `sudo touch "/Library/Application
     Support/telepresence/usage-opt-out"` on macOS, or
     `New-Item C:\ProgramData\Telepresence\usage-opt-out` on Windows). The
     marker, when present, unconditionally overrides `usage.enabled`.
  2. **`usage.enabled: false` in `config.yml`** — set at the per-user level
     (in `$XDG_CONFIG_HOME/telepresence/config.yml` or equivalent) or
     machine-wide (next to the marker file location). When disabled, no
     report is constructed and nothing is buffered or sent.
  3. **Empty `collectorAddress`** — useful for air-gapped environments.
     Reports are still constructed but never dialed out; the FIFO ages them
     out silently. This is the only opt-out that's also valid in the Helm
     chart for the traffic-manager (`--set usage.collectorAddress=`).

| Field              | Description                                                                                                                                                                                            | Type                 | Default            |
|--------------------|--------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------|----------------------|--------------------|
| `enabled`          | Whether the CLI/user-daemon produces and sends anonymous reports.                                                                                                                                      | [boolean][yaml-bool] | `true`             |
| `collectorAddress` | `host:port` of the gRPC collector to dial. Must be a DNS name (not an IP literal) when `insecure` is `false`, since TLS verification relies on SNI. Set to an empty string to drop reports on the floor. | [string][yaml-str]   | `usg.tada.se:443`  |
| `insecure`         | Dial the collector without TLS. Intended for local testing against a self-hosted collector; leave at the default for any real deployment.                                                              | [boolean][yaml-bool] | `false`            |

Example: disable reporting for every user of a given Traffic Manager by
setting it globally:

```yaml
client:
  usage:
    enabled: false
```

Or disable it for the local user only by adding the same block (without the
top-level `client` key) to the workstation's `config.yml`:

```yaml
usage:
  enabled: false
```

## Local Overrides

In addition, it is possible to override each of these variables at the local level by setting up new values in local config files.
There are two types of config values that can be set locally: those that apply to all clusters, which are set in a single `config.yml` file, and those
that only apply to specific clusters, which are set as extensions to the `$KUBECONFIG` file.

### Client Config
Telepresence uses a `config.yml` file to store and change those configuration values that will be used by the Telepresence client.
The location of this file varies based on your OS:

* macOS: `$HOME/Library/Application Support/telepresence/config.yml`
* Linux: `$XDG_CONFIG_HOME/telepresence/config.yml` or, if that variable is not set, `$HOME/.config/telepresence/config.yml`
* Windows: `%APPDATA%\telepresence\config.yml`

### Values

The definitions of the values in the `config.yml` are identical to those values in the `client` config above, but without the top level `client` key.

Here is an example configuration to show you the conventions of how Telepresence is configured:
**note: This config shouldn't be used verbatim, since the registry `privateRepo` used doesn't exist**

```yaml
timeouts:
  helm: 1m
  intercept: 10s
logLevels:
  userDaemon: debug
images:
  registry: privateRepo # This overrides the default ghcr.io/telepresenceio registry
  agentImage: tel2:$version$ # This overrides the agent image to inject when attaching to a workload
grpc:
  maxReceiveSize: 10Mi
```


## Workstation Per-Cluster Configuration

Configuration that is specific to a cluster connection can also be overridden per-workstation by modifying your `$KUBECONFIG` file.
It is recommended that you do not do this, and instead rely on upstream values provided to the Traffic Manager. This ensures
that all users that connect to the Traffic Manager will behave the same.
An important exception to this is the [`cluster.defaultManagerNamespace` configuration](#manager) which must be set locally.

### Values

The definitions of the values in the Telepresence kubeconfig extension are identical to those values in the `config.yml` config. The values will be merged into the config and have higher
priority when Telepresence is connected to the extended cluster.

Example kubeconfig:
```yaml
apiVersion: v1
clusters:
- cluster:
    server: https://127.0.0.1
    extensions:
    - name: telepresence.io
      extension:
        cluster:
          defaultManagerNamespace: staging
        dns:
          includeSuffixes: [.private]
          excludeSuffixes: [.se, .com, .io, .net, .org, .ru]
        routing:
          neverProxySubnets: [10.0.0.0/16]
          alsoProxySubnets: [10.0.5.0/24]
  name: example-cluster
```

#### Manager

This is the one cluster configuration that cannot be set using the Helm chart because it defines how Telepresence  connects to
the Traffic manager. When not default, that setting needs to be configured in the workstation's kubeconfig for the cluster.

The `cluster.defaultManagerNamespace` key contains configuration for finding the `traffic-manager` that telepresence will connect to.

Here is an example kubeconfig that will instruct telepresence to connect to a manager in namespace `staging`. The setting can be overridden using the Telepresence connect flag `--manager-namespace`.

Please note that the `cluster.defaultManagerNamespace` can be set in the `config.yml` too, but will then not be unique per cluster.

```yaml
apiVersion: v1
clusters:
  - cluster:
      server: https://127.0.0.1
      extensions:
        - name: telepresence.io
          extension:
            cluster:
              defaultManagerNamespace: staging
    name: example-cluster
```

[yaml-bool]: https://yaml.org/type/bool.html
[yaml-float]: https://yaml.org/type/float.html
[yaml-int]: https://yaml.org/type/int.html
[yaml-seq]: https://yaml.org/type/seq.html
[yaml-str]: https://yaml.org/type/str.html
[quantity]: ../common/quantity.md
[go-duration]: https://pkg.go.dev/time#ParseDuration
[slog-level]: https://pkg.go.dev/log/slog#Level
[cidr]: https://www.geeksforgeeks.org/classless-inter-domain-routing-cidr/
