---
title: Connection Routing
toc_min_heading_level: 2
toc_max_heading_level: 2
---

# Connection Routing

## The Virtual Network Interface

The Telepresence daemon creates a Virtual Network Interface (VIF) when it connects to the cluster. The VIF routes the cluster's subnets so that every local tool can reach cluster services, and it intercepts DNS requests so that cluster names resolve (see [DNS resolution](#dns-resolution) below).

The VIF is a TUN-device, which means that it communicates with the workstation in terms of L3 IP-packets. The daemon recognizes UDP and TCP packets and tunnels their payload to the traffic-manager via its encrypted gRPC API. The traffic-manager then establishes the corresponding connections in the cluster. All protocol negotiation takes place in the client, because the VIF takes care of the L3 to L4 translation (i.e. the tunnel is L4, not L3). Both TCP and UDP are routed.

There is no need to tamper with firewalls in order to establish IP routes. The VIF makes the cluster subnets available during connect, and the kernel performs the routing automatically. When the session ends, the kernel is also responsible for cleaning up.

On Linux, the daemon tells NetworkManager not to manage the VIF, so that NetworkManager doesn't run its connectivity check, dispatcher scripts, or other activation steps on it. The setting is made over D-Bus and lasts for the lifetime of the VIF. If the daemon logs a warning that it failed to make NetworkManager leave the device unmanaged, the same effect can be achieved with a NetworkManager configuration file, for example `/etc/NetworkManager/conf.d/telepresence.conf`:

```ini
[device-telepresence]
match-device=interface-name:tel*
managed=0
```

followed by `systemctl reload NetworkManager`.

## DNS resolution

The Telepresence DNS resolver is dynamically configured to resolve names using the namespaces currently managed by the Traffic Manager. Processes running locally on the workstation have network access to all services in the currently connected namespace by service-name only, and to services in the other managed namespaces using `<service-name>.<namespace>`.

When requesting a connection to a host, the IP of that host must be determined. Telepresence provides DNS resolvers to help with this task. There are currently four types of resolvers but only one of them will be used on a workstation at any given time. Common for all of them is that they will propagate a selection of the host lookups to be performed in the cluster. The selection normally includes all names ending with `.cluster.local` or a currently mapped namespace but more entries can be added to the list using the `includeSuffixes` or `mappings` option in the
[cluster DNS configuration](config.md#dns) 

### Cluster side DNS lookups
The cluster side host lookup will be performed by a traffic-agent in the connected namespace, or by the traffic-manager if no such agent exists.

### macOS resolver
This resolver hooks into the macOS DNS system by creating files under `/etc/resolver`. Those files correspond to some domain and contain the port number of the Telepresence resolver. Telepresence creates one such file for each of the currently mapped namespaces and `include-suffixes` option. The file `telepresence.local` contains a search path that is configured based on currently connected namespace so that single label names can be resolved correctly.

### Linux systemd-resolved resolver
This resolver registers itself as part of telepresence's [VIF](#the-virtual-network-interface) using `systemd-resolved` and uses the DBus API to configure domains and routes that corresponds to the connected namespace and the namespaces managed by the Traffic Manager.

### Linux overriding resolver
Linux systems that aren't configured with `systemd-resolved` will use this resolver. A typical case is when running Telepresence [inside a docker container](../howtos/inside-container.md). During initialization, the resolver will first establish a _fallback_ connection to the IP passed as `--dns`, the one configured as `local-ip` in the [local DNS configuration](config.md#dns), or the primary `nameserver` registered in `/etc/resolv.conf`. It will then use iptables to actually override that IP so that requests to it instead end up in the overriding resolver, which unless it succeeds on its own, will use the _fallback_.

### Windows resolver
This resolver uses the DNS resolution capabilities of the [win-tun](https://www.wintun.net/) device in conjunction with [Win32_NetworkAdapterConfiguration SetDNSDomain](https://docs.microsoft.com/en-us/powershell/scripting/samples/performing-networking-tasks?view=powershell-7.2#assigning-the-dns-domain-for-a-network-adapter).

### Supported query types
The Telepresence DNS resolver is capable of resolving queries of type `A`, `AAAA`, `CNAME`, `MX`, `NS`, `PTR`, `SRV`, and `TXT`.

### DNS caching
The Telepresence DNS resolver often changes its configuration. Telepresence will not flush the host's DNS caches. Instead, all records will have a short Time To Live (TTL) so that such caches evict the entries quickly. This causes increased load on the Telepresence resolver (shorter TTL means more frequent queries) and to cater for that, telepresence now has an internal cache to minimize the number of DNS queries that it sends to the cluster. This cache is flushed as needed without causing instabilities.

## Routing

### Subnets
The Telepresence `traffic-manager` service is responsible for discovering the cluster's service subnet and all subnets used by the pods. In order to do this, it needs permission to create a dummy service[^1] in its own namespace, and the ability to list, get, and watch nodes and pods. Most clusters will expose the pod subnets as `podCIDR` in the `Node` while others, like Amazon EKS, don't. Telepresence will then fall back to deriving the subnets from the IPs of all pods. If you'd like to choose a specific method for discovering subnets, or want to provide the list yourself, you can use the `podCIDRStrategy` configuration value in the [helm](../install/manager.md) chart to do that.

The complete set of subnets that the [VIF](#the-virtual-network-interface) will be configured with is dynamic and may change during a connection's life cycle as new nodes arrive or disappear from the cluster. The set consists of what the traffic-manager finds in the cluster, and the subnets configured using the [also-proxy](config.md#alsoproxysubnets) configuration option. Telepresence will remove subnets that are equal to, or completely covered by, other subnets.

### Connection origin
A request to connect to an IP-address that belongs to one of the subnets of the [VIF](#the-virtual-network-interface) will cause a connection request to be made in the cluster. As with host name lookups, the request will originate from a traffic-agent in the connected namespace, or by the traffic-manager when no agent is present.

There are multiple reasons for doing this. One is that it is important that the request originates from the correct namespace. Example:

```bash
curl some-host
```
results in a http request with header `Host: some-host`. Now, if a service-mesh like Istio performs header-based routing, then it will fail to find that host unless the request originates from the same namespace as the host resides in. Another reason is that the configuration of a service mesh can contain very strict rules. If the request then originates from the wrong pod, it will be denied.

## Recursion detection
It is common that clusters used in development, such as Minikube, Minishift or k3s, run on the same host as the Telepresence client, often in a Docker container. Such clusters may have access to host network, which means that both DNS and L4 routing may be subjected to recursion.

### DNS recursion
The DNS server of a local cluster forwards a name that it cannot resolve to its upstream server, and on a local cluster that server is the workstation. The query then arrives at the Telepresence DNS resolver again, which sends it to the cluster once more. The lookup goes in circles until it times out.

A pod resolves a short name by trying it with each entry of its DNS search list. The first entries are inside the cluster domain, and the cluster's DNS server answers those itself. The last attempts are outside the cluster domain, and those are the ones that get forwarded.

Telepresence stops the loop on the cluster side. When the client setting [dns.recursionCheck](config.md#recursioncheck) is on, the client marks each lookup of a name that belongs to the cluster, and the `traffic-manager` or `traffic-agent` that resolves it then only tries the name inside the cluster domain. A name that does not exist gets the answer "not found" at once, and nothing is forwarded to the workstation.

The Helm chart turns the setting on for all clients when the [route controller](route-controller.md#enabling-the-route-controller) is enabled, which it is by default on a local cluster. A name that matches `dns.includeSuffixes` is not covered, because such a name is meant to be resolved outside the cluster.

##### Footnotes:
[^1]: The error message from an attempt to create a service in a bad subnet contains the service subnet. The trick of creating a dummy service is currently the only way to get Kubernetes to expose that subnet.
