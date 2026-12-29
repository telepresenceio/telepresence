---
title: telepresence
description: Connect your workstation to a Kubernetes cluster
hide_table_of_contents: true
---

Connect your workstation to a Kubernetes cluster

## Synopsis:

Telepresence can connect to a cluster and route all outbound traffic from your
workstation to that cluster so that software running locally can communicate
as if it executed remotely, inside the cluster. This is achieved using the
command:
```bash
telepresence connect
```

Telepresence can also intercept traffic intended for a specific service in a
cluster and redirect it to your local workstation:

```bash
telepresence intercept &lt;name of service&gt;
```

Telepresence uses a background process, the user daemon, to manage the cluster
session, and a system service, the root daemon, to modify the workstation's
network and DNS so that the cluster's services become available locally.

If Telepresence was installed as a standalone binary, the system service will
not be present. A root daemon must then be started using sudo, which may
result in a password prompt.

### Usage:
```
  telepresence [command] [flags]
```

### Available Commands:
| Command | Description |
|---------|-------------|
| [apply](telepresence_apply) | Bring the workstation to the state described by a manifest |
| [completion](telepresence_completion) | Generate a shell completion script |
| [compose](telepresence_compose) | Define and run multi-container applications with Telepresence and Docker |
| [config](telepresence_config) | Telepresence configuration commands |
| [connect](telepresence_connect) | Connect to a cluster |
| [curl](telepresence_curl) | curl with daemon network |
| [delete](telepresence_delete) | Tear down the state described by a manifest |
| [detach](telepresence_detach) | Remove existing attachment |
| [docker-run](telepresence_docker-run) | Docker run with daemon network |
| [gather-logs](telepresence_gather-logs) | Gather logs from traffic-manager, traffic-agent, user and root daemons, and export them into a zip file. |
| [genyaml](telepresence_genyaml) | Generate YAML for use in kubernetes manifests. |
| [helm](telepresence_helm) | Helm commands using the embedded Telepresence Helm chart. |
| [ingest](telepresence_ingest) | Ingest a container |
| [intercept](telepresence_intercept) | Intercept a service |
| [list](telepresence_list) | List current intercepts |
| [list-contexts](telepresence_list-contexts) | Show all contexts |
| [list-namespaces](telepresence_list-namespaces) | Show all namespaces |
| [loglevel](telepresence_loglevel) | Temporarily change the log-level of the traffic-manager, traffic-agent, and user and root daemons |
| [mcp](telepresence_mcp) | MCP server management |
| [quit](telepresence_quit) | Tell telepresence daemons to quit |
| [rbac](telepresence_rbac) | Generate or check the RBAC that installing or using Telepresence needs |
| [replace](telepresence_replace) | Replace a container |
| [revoke](telepresence_revoke) | Revoke an intercept by intercept ID. The intercept ID must be in the format &lt;session_id&gt;:&lt;intercept_name&gt; |
| [serve](telepresence_serve) | Start the browser on a remote service |
| [setup](telepresence_setup) | Analyze the cluster and propose or apply a traffic-manager configuration |
| [status](telepresence_status) | Show connectivity status |
| [uninstall](telepresence_uninstall) | Uninstall telepresence agents |
| [version](telepresence_version) | Show version |
| [wiretap](telepresence_wiretap) | Wiretap a Service |

### Flags:
```
  -h, --help[=true|false]   help for telepresence
```

### Global Flags:
```
      --config string     Path to the Telepresence configuration file
      --format string     Set the output format, supported values are 'json', 'yaml', 'json-stream', and 'default' (default &quot;default&quot;)
      --progress string   Set type of progress output (auto, tty, plain, json, quiet) (default &quot;auto&quot;)
      --use string        Match expression that uniquely identifies the daemon container
```

Use `telepresence [command] --help` for more information about a command.
