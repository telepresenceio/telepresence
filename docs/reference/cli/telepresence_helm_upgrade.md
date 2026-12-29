---
title: telepresence helm upgrade
description: Upgrade telepresence traffic manager
hide_table_of_contents: true
---

Upgrade telepresence traffic manager

### Usage:
```
  telepresence helm upgrade [flags]
```

### Flags:
```
      --allow-conflicting-subnets strings   Comma separated list of CIDR that will be allowed to conflict with local subnets
      --also-proxy strings                  Additional comma separated list of CIDR to proxy
      --create-namespace[=true|false]       create the release namespace if not present (default true)
      --docker[=true|false]                 Start, or connect to, daemon in a docker container
      --expose stringArray                  Port that a containerized daemon will expose. See docker run -p for more info. Can be repeated
  -h, --help[=true|false]                   help for upgrade
      --hostname string                     Hostname used by a containerized daemon
      --manager-namespace string            The namespace where the traffic manager is to be found. Overrides any other manager namespace set in config
      --mapped-namespaces strings           Comma separated list of namespaces considered by DNS resolver and NAT for outbound connections. Defaults to all namespaces
      --name string                         Optional name to use for the connection
  -n, --namespace string                    If present, the namespace scope for this CLI request
      --never-proxy strings                 Comma separated list of CIDR to never proxy
      --no-hooks[=true|false]               disable pre/post upgrade hooks
      --proxy-via strings                   Use Network Address Translation to create virtual IPs for the given CIDR, and route via WORKLOAD. Must be in the form CIDR=WORKLOAD. CIDR can be substituted for the symbolic name &quot;service&quot;, &quot;pods&quot;, &quot;also&quot;, or &quot;all&quot;.
      --reroute-local strings               Reroute port on local host to remote host. Format is &lt;local port&gt;:&lt;host&gt;:&lt;port&gt;[/{tcp,udp}]. &lt;port&gt; can be symbolic when &lt;host&gt; is a service name.
      --reroute-remote strings              Reroute port on remote host. Format is &lt;host&gt;:&lt;port&gt;:&lt;new port&gt;[/{tcp,udp}]. &lt;port&gt; can be symbolic when &lt;host&gt; is a service name.
      --reset-values[=true|false]           when upgrading, reset the values to the ones built into the chart
      --reuse-values[=true|false]           when upgrading, reuse the last release's values and chart defaults and merge in any overrides from the command line via --set and -f. Without this flag and without values, an upgrade uses the new chart's defaults with the values supplied earlier on top
      --set stringArray                     specify a value as a.b=v (can specify multiple or separate values with commas: a.b=v1,a.c=v2)
      --set-file stringArray                set values from respective files specified via the command line (can specify multiple or separate values with commas: key1=path1,key2=path2)
      --set-json stringArray                set JSON values on the command line (can specify multiple or separate values with commas: a.b=jsonval1,a.c=jsonval2)
      --set-string stringArray              set STRING values on the command line (can specify multiple or separate values with commas: a.b=val1,a.c=val2)
  -f, --values stringArray                  specify values in a YAML file or a URL (can specify multiple)
      --version string                      the telepresence version if different from the client's version. May be a range (e.g. ^2.21.0)
      --vnat strings                        Use Network Address Translation to create virtual IPs for the given CIDR. CIDR can be substituted for the symbolic name &quot;service&quot;, &quot;pods&quot;, &quot;also&quot;, or &quot;all&quot;.
```

### Kubernetes flags:
```
      --as string                               Username to impersonate for the operation. User could be a regular user or a service account in a namespace.
      --as-group stringArray                    Group to impersonate for the operation, this flag can be repeated to specify multiple groups.
      --as-uid string                           UID to impersonate for the operation.
      --as-user-extra stringArray               User extras to impersonate for the operation, this flag can be repeated to specify multiple values for the same key.
      --cache-dir string                        Default cache directory (default &quot;$HOME/.kube/cache&quot;)
      --certificate-authority string            Path to a cert file for the certificate authority
      --client-certificate string               Path to a client certificate file for TLS
      --client-key string                       Path to a client key file for TLS
      --cluster string                          The name of the kubeconfig cluster to use
      --context string                          The name of the kubeconfig context to use
      --disable-compression[=true|false]        If true, opt-out of response compression for all requests to the server
      --insecure-skip-tls-verify[=true|false]   If true, the server's certificate will not be checked for validity. This will make your HTTPS connections insecure
      --kubeconfig string                       Path to the kubeconfig file to use for CLI requests.
      --proxy-url string                        Proxy URL to use for requests to the API server
      --request-timeout string                  The length of time to wait before giving up on a single server request. Non-zero values should contain a corresponding time unit (e.g. 1s, 2m, 3h). A value of zero means don't timeout requests. (default &quot;0&quot;)
  -s, --server string                           The address and port of the Kubernetes API server
      --tls-server-name string                  Server name to use for server certificate validation. If it is not provided, the hostname used to contact the server is used
      --token string                            Bearer token for authentication to the API server
      --user string                             The name of the kubeconfig user to use
```

### Global Flags:
```
      --config string     Path to the Telepresence configuration file
      --format string     Set the output format, supported values are 'json', 'yaml', 'json-stream', and 'default' (default &quot;default&quot;)
      --progress string   Set type of progress output (auto, tty, plain, json, quiet) (default &quot;auto&quot;)
      --use string        Match expression that uniquely identifies the daemon container
```
