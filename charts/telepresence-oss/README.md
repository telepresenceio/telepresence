# Telepresence

[Telepresence](https://telepresence.io/) is a tool
that allows for local development of microservices running in a remote
Kubernetes cluster.

This chart manages the server-side components of Telepresence so that an
operations team can give limited access to the cluster for developers to work on
their services.

## Install

The telepresence binary embeds the helm chart, so the easiest way to install is:

```sh
$ telepresence helm install [--set x=y | --values <values file>]
```

## Configuration

The following tables lists the configurable parameters of the Telepresence chart and their default values.

| Parameter                                            | Description                                                                                                                                                         | Default                                                                     |
|------------------------------------------------------|---------------------------------------------------------------------------------------------------------------------------------------------------------------------|-----------------------------------------------------------------------------|
| affinity                                             | Define the `Node` Affinity and Anti-Affinity for the Traffic Manager.                                                                                               | `{}`                                                                        |
| agent.enableConsumptionMetrics                       | Whether traffic-agents report consumption metrics to the traffic-manager. Only has an effect when `prometheus.port` is set.                                         | `true`                                                                      |
| agent.enableH2cProbing                               | Whether the traffic-agent probes non-TLS ports for HTTP/2 clear-text (h2c) support. Ports that declare an `appProtocol` are never probed.                           | `true`                                                                      |
| agent.image.name                                     | The name of the injected agent image                                                                                                                                | `""`                                                                        |
| agent.image.pullPolicy                               | Pull policy in the webhook for the traffic agent image                                                                                                              | `IfNotPresent`                                                              |
| agent.image.pullSecrets                              | The `Secret` storing any credentials needed to access the image in a private registry.                                                                              |                                                                             |
| agent.image.tag                                      | The tag for the injected agent image                                                                                                                                | `""` (Defined in `appVersion` Chart.yaml)                                   |
| agent.image.registry                                 | The registry for the injected agent image                                                                                                                           | `ghcr.io/telepresenceio`                                                    |
| agent.initResources                                  | The resources for the injected init container                                                                                                                       |                                                                             |
| agent.logLevel                                       | The logging level for the traffic-agent                                                                                                                             | defaults to logLevel                                                        |
| agent.maxIdleTime                                    | Maximum time the agent is idle (no attachments involving the workload) before it is cleaned up by the traffic manager                                               | `0h` (infinite, never cleaned up)                                           |
| agent.mountPolicies                                  | The policies for the agents. Key is either volume name or path prefix starting with '/'                                                                             | `/tmp`: Local                                                               |
| agent.port                                           | The port number of the first port that the traffic-agent uses.                                                                                                      | `9900`                                                                      |
| agent.resources                                      | The resources for the injected agent container                                                                                                                      |                                                                             |
| agent.securityContext                                | The security context to use for the injected agent container. Unless `runAsGroup` is set explicitly, the agent is assigned a distinct primary group (default 7439) that tells its traffic apart from the application's | defaults to the securityContext of the first container of the app           |
| agent.initSecurityContext                            | The security context to use for the injected init container                                                                                                         | `{}`                                                                        |
| agent.initContainer.enabled                          | Whether to enable/disable injection of the initContainer                                                                                                            | true                                                                        |
| agent.serviceMesh.dialSubnets                        | Subnets for which outbound connections from the traffic-agent must pass through the service-mesh proxy instead of bypassing it, e.g. Istio's ServiceEntry range `240.240.0.0/16`. | `[]`                                                                        |
| agent.watchRetryInterval                             | The interval between a traffic-agent's attempts to restart a watch after it loses its gRPC connection to the traffic-manager.                                       | `10s`                                                                       |
| agentInjector.certificate.accessMethod               | Method used by the agent injector to access the certificate (watch or mount).                                                                                       | `watch`                                                                     |
| agentInjector.certificate.certmanager.commonName     | The common name of the generated Certmanager certificate.                                                                                                           | `agent-injector`                                                            |
| agentInjector.certificate.certmanager.duration       | The certificate validity duration. (optional value)                                                                                                                 | `2160h0m0s`                                                                 |
| agentInjector.certificate.certmanager.issuerRef.kind | The Issuer kind to use to generate the self signed certificate. (Issuer of ClusterIssuer)                                                                           | `Issuer`                                                                    |
| agentInjector.certificate.certmanager.issuerRef.name | The Issuer name to use to generate the self signed certificate.                                                                                                     | `telepresence`                                                              |
| agentInjector.certificate.method                     | Method used when generating the certificate used for mutating webhook (helm, supplied, or certmanager).                                                             | `helm`                                                                      |
| agentInjector.certificate.regenerate                 | Whether the certificate used for the mutating webhook should be regenerated.                                                                                        | `false`                                                                     |
| agentInjector.certificate.altNames                   | Extra Subject Alternative Names added to the webhook certificate, in addition to the default in-cluster Service names. Needed when reaching the webhook by URL.       | `[]`                                                                        |
| agentInjector.enabled                                | Enable/Disable the agent-injector and its webhook.                                                                                                                  | `true`                                                                      |
| agentInjector.name                                   | Name to use with objects associated with the agent-injector.                                                                                                        | `agent-injector`                                                            |
| agentInjector.injectPolicy                           | Determines when an agent is injected, possible values are `OnDemand` and `WhenEnabled`                                                                              | `OnDemand`                                                                  |
| agentInjector.mutationAware                          | Include changes that other injectors make to the pod template. Requires `agentInjector.webhook.reinvocationPolicy` to be `IfNeeded`.                                | `true`                                                                      |
| agentInjector.secret.name                            | The name of the secret the agent-injector webhook uses for authorization with the kubernetes api will expose.                                                       | `mutator-webhook-tls`                                                       |
| agentInjector.service.type                           | Type of the agent-injector Service. Empty inherits the chart-wide `service.type`. Set to `NodePort` to expose the webhook to an API server outside the pod network. | `""`                                                                        |
| agentInjector.service.port                           | Port the agent-injector Service listens on. Empty inherits `agentInjector.webhook.port`. Set (e.g. `443`) to front the webhook on a different external port via a LoadBalancer; the Service still targets the container's `https` port. | `""`                                                  |
| agentInjector.service.nodePort                       | Fixed node port for the agent-injector Service when `agentInjector.service.type` is `NodePort`. Empty lets Kubernetes allocate one.                                  | `""`                                                                        |
| agentInjector.webhook.admissionReviewVersions:       | List of supported admissionReviewVersions.                                                                                                                          | `["v1"]`                                                                    |
| agentInjector.webhook.failurePolicy:                 | Action to take on unexpected failure or timeout of webhook.                                                                                                         | `Ignore`                                                                    |
| agentInjector.webhook.name                           | The name of the agent-injector webhook                                                                                                                              | `agent-injector-webhook`                                                    |
| agentInjector.webhook.objectSelector                 | Optional label selector to limit which pods the mutating webhook applies to                                                                                         | `{}`                                                                        |
| ~~agentInjector.webhook.namespaceSelector~~:         | The namespaceSelector used by the agent-injector webhook when the traffic-manager is not namespaced.  Deprecated, use top level `namespaces` or `namespaceSelector` | {}                                                                          |
| agentInjector.webhook.port:                          | Port for the service that provides the admission webhook                                                                                                            | `8443`                                                                      |
| agentInjector.webhook.reinvocationPolicy:            | Specify if the webhook may be called again after the initial webhook call. Possible values are `Never` and `IfNeeded`.                                              | `IfNeeded`                                                                  |
| agentInjector.webhook.servicePath:                   | Path to the service that provides the admission webhook                                                                                                             | `/traffic-agent`                                                            |
| agentInjector.webhook.url                            | Reach the webhook at this URL instead of the in-cluster Service. Use with `agentInjector.service` (NodePort) and `agentInjector.certificate.altNames`.               | `""`                                                                        |
| agentInjector.webhook.sideEffects:                   | Any side effects the admission webhook makes outside of AdmissionReview.                                                                                            | `None`                                                                      |
| agentInjector.webhook.timeoutSeconds:                | Timeout of the admission webhook                                                                                                                                    | `5`                                                                         |
| apiPort                                              | The port used by the Traffic Manager gRPC API                                                                                                                       | 8081                                                                        |
| client.cluster.mappedNamespaces                      | Namespaces delivered to connecting clients as their default mapped namespaces. A client's `--mapped-namespaces` flag or `config.yml` setting overrides it.          | `[]`                                                                        |
| client.connectionTTL                                 | Deprecated: using grpc.connectionTTL                                                                                                                                | `24h`                                                                       |
| client.dns.excludeSuffixes                           | Suffixes for which the client DNS resolver will always fail (or fallback in case of the overriding resolver)                                                        | `[".com", ".io", ".net", ".org", ".ru"]`                                    |
| client.dns.includeSuffixes                           | Suffixes for which the client DNS resolver will always attempt to do a lookup. Includes have higher priority than excludes.                                         | `[]`                                                                        |
| client.dns.recursionCheck                            | Stop the client from letting the cluster's DNS forward a cluster name to its upstream server. When unset, true if the route-controller is enabled.                  | unset                                                                       |
| client.intercept.localShortcut                       | Connect local traffic to destinations covered by the client's own intercepts directly to the local intercept handler instead of tunneling to the cluster            | `true`                                                                      |
| client.intercept.localShortcutIsGlobal               | Apply the local shortcut to all intercepts, including those with header or path filters                                                                             | `true`                                                                      |
| client.nodeAgent.enabled                             | Cluster-wide default for the client's `--node-agent` flag. A client's `config.yml` setting or the flag itself overrides it.                                         | `nodeAgent.enabled`                                                         |
| client.routing.allowConflictingSubnets               | Allow the specified subnets to be routed even if they conflict with other routes on the local machine.                                                              | `[]`                                                                        |
| client.routing.alsoProxySubnets                      | The virtual network interface of connected clients will also proxy these subnets                                                                                    | `[]`                                                                        |
| client.routing.neverProxySubnets                     | The virtual network interface of connected clients never proxy these subnets                                                                                        | `[]`                                                                        |
| clientRbac.create                                    | Create RBAC resources for non-admin users with this release.                                                                                                        | `false`                                                                     |
| clientRbac.legacyAccess                              | Include the rules that clients older than 2.32, or installs that override `apiPort`, need to find the traffic-manager pod and gather logs. When `false`, the connect Role only allows port-forwarding to the traffic-manager pod. | `true`                                                                      |
| ~~clientRbac.namespaced~~                            | Restrict the users to specific namespaces. Deprecated and no longer used.                                                                                           | `false`                                                                     |
| clientRbac.namespaces                                | The namespaces to give users access to.                                                                                                                             | Traffic Manager's namespaces (unless dynamic)                               |
| clientRbac.ruleExtras                                | Add the rules from a `clientRbac-ruleExtras` named template, defined by a parent chart, to the client Roles.                                                        | `false`                                                                     |
| clientRbac.subjects                                  | The user accounts to tie the created roles to.                                                                                                                      | `{}`                                                                        |
| externalEndpoint.enabled                             | Publish an external TLS gRPC listener that clients connect to without contacting the Kubernetes API server. Requires `security.authentication.mode` `enforcing` and exactly one of `externalEndpoint.tls.secretName` and `externalEndpoint.tls.certManager.enabled`. | `false`                                                                     |
| externalEndpoint.port                                | The container port that the external listener binds to.                                                                                                             | `8444`                                                                      |
| externalEndpoint.service.annotations                 | Annotations to add to the external endpoint `Service`, e.g. cloud load balancer settings.                                                                           | `{}`                                                                        |
| externalEndpoint.service.port                        | The port that the external endpoint `Service` listens on.                                                                                                           | `443`                                                                       |
| externalEndpoint.service.type                        | The type of the external endpoint `Service`.                                                                                                                        | `LoadBalancer`                                                              |
| externalEndpoint.tls.certManager.dnsNames            | The Subject Alternative Names of the certificate that cert-manager issues, e.g. the DNS name that clients use to reach the external `Service`.                      | `[]`                                                                        |
| externalEndpoint.tls.certManager.enabled             | Have cert-manager issue the listener's certificate into the `traffic-manager-external-tls` Secret.                                                                  | `false`                                                                     |
| externalEndpoint.tls.certManager.issuerRef           | The cert-manager issuer to request the certificate from, e.g. `{name: my-issuer, kind: ClusterIssuer}`.                                                             | `{}`                                                                        |
| externalEndpoint.tls.secretName                      | An existing `kubernetes.io/tls` Secret, in the traffic-manager's namespace, for the listener to use.                                                                | `""`                                                                        |
| extraEnv                                             | Extra environment variables for the traffic-manager container, and for the quic-forwarder container when `quicTunnel.enabled` is `true`.                            | `[]`                                                                        |
| extraVolumeMounts                                    | Extra volume mounts for the traffic-manager container, and for the quic-forwarder container when `quicTunnel.enabled` is `true`.                                    | `[]`                                                                        |
| extraVolumes                                         | Extra volumes for the traffic-manager pod, and for the quic-forwarder pod when `quicTunnel.enabled` is `true`.                                                      | `[]`                                                                        |
| grpc.connectionTTL                                   | The time that the traffic-manager will retain a client connection without any sign of life from the workstation                                                     | `24h`                                                                       |
| grpc.maxReceiveSize                                  | Max size of a gRCP message                                                                                                                                          | `4Mi`                                                                       |
| hooks.busybox.image                                  | The name of the image to use for busybox.                                                                                                                           | `busybox`                                                                   |
| hooks.busybox.imagePullSecrets                       | The `Secret` storing any credentials needed to access the image in a private registry.                                                                              | `[]`                                                                        |
| hooks.busybox.registry                               | The registry to download the image from.                                                                                                                            | `docker.io`                                                                 |
| hooks.busybox.tag                                    | Override the version of busybox to be installed.                                                                                                                    | `latest`                                                                    |
| hooks.curl.registry                                  | The repository to download the image from.                                                                                                                          | `docker.io`                                                                 |
| hooks.curl.image                                     | The name of the image to use for curl.                                                                                                                              | `curlimages/curl`                                                           |
| hooks.curl.imagePullSecrets                          | The `Secret` storing any credentials needed to access the image in a private registry.                                                                              | `[]`                                                                        |
| hooks.curl.pullPolicy                                | Pull policy used when pulling the curl image.                                                                                                                       | `IfNotPresent`                                                              |
| hooks.curl.tag                                       | Override the version of busybox to be installed.                                                                                                                    | `latest`                                                                    |
| hooks.podSecurityContext                             | The Kubernetes SecurityContext for the chart hooks `Pod`                                                                                                            | `{}`                                                                        |
| image.registry                                       | The repository to download the image from. Set `TELEPRESENCE_REGISTRY=image.registry` locally if changing this value.                                               | `ghcr.io/telepresenceio`                                                    |
| hooks.resources                                      | Define resource requests and limits for the chart hooks                                                                                                             | `{}`                                                                        |
| hooks.securityContext                                | The Kubernetes SecurityContext for the chart hooks `Container`                                                                                                      | securityContext                                                             |
| hostNetwork                                          | Run the traffic-manager pod in the host's network namespace, e.g. when the API server cannot reach the agent-injector webhook in the pod network.                   | `false`                                                                     |
| image.imagePullSecrets                               | The `Secret` storing any credentials needed to access the image in a private registry.                                                                              | `[]`                                                                        |
| image.name                                           | The name of the image to use for the traffic-manager                                                                                                                | `tel2`                                                                      |
| image.pullPolicy                                     | How the `Pod` will attempt to pull the image.                                                                                                                       | `IfNotPresent`                                                              |
| image.tag                                            | Override the version of the Traffic Manager to be installed.                                                                                                        | `""` (Defined in `appVersion` Chart.yaml)                                   |
| intercept.allowGlobalIntercepts                      | Allow global intercepts. When `false`, only HTTP intercepts with header or path filters are allowed.                                                                | `true`                                                                      |
| intercept.environment.excluded                       | Names of environment variables to remove from the environment that the traffic-manager sends to clients.                                                            | `[]`                                                                        |
| intercept.inactiveBlockTimeout                       | How long an intercept held by an unreachable or inactive client blocks conflicting intercepts. After that, a conflicting intercept may remove it.                   | `10m`                                                                       |
| livenessProbe                                        | Define livenessProbe for the Traffic Manager.                                                                                                                        | `{}`                                                                        |
| logLevel                                             | Define the logging level of the Traffic Manager                                                                                                                     | `debug`                                                                     |
| logStreaming.chunkSize                               | The maximum size of each log chunk that the traffic-manager streams to `telepresence gather-logs`.                                                                  | `64Ki`                                                                      |
| logStreaming.deadline                                | The maximum duration of a single log streaming request.                                                                                                             | `5m`                                                                        |
| logStreaming.podByteLimit                            | The maximum number of bytes streamed from each pod in a single log streaming request.                                                                               | `10Mi`                                                                      |
| logStreaming.podConcurrency                          | The maximum number of pods that a single log streaming request reads from concurrently.                                                                             | `4`                                                                         |
| managerRbac.create                                   | Create RBAC resources for traffic-manager with this release.                                                                                                        | `true`                                                                      |
| managerRbac.patchWorkloads                           | Grant the traffic-manager `patch` on workloads. Needed to restart a workload through its controller when its pods can't be evicted.                                 | `true`                                                                      |
| ~~managerRbac.namespaced~~                           | Whether the traffic manager should be restricted to specific namespaces. Deprecated and no longer used.                                                             | `false`                                                                     |
| ~~managerRbac.namespaces~~                           | Which namespaces the traffic manager should be restricted to. Deprecated, use top level `namespaces` or `namespaceSelector`                                         | `[]`                                                                        |
| maxNamespaceSpecificWatchers                         | Threshold controlling when the traffic-manager switches from using watchers for each managed namespace to using cluster-wide watchers.                              | `10`                                                                        |
| nameOverride                                         | The prefix of the names of the client RBAC objects, which are named `<prefix>-<traffic-manager namespace>`.                                                         | `telepresence-oss`                                                          |
| namespaces                                           | Declares a fixed set of managed namespaces. Mutually exclusive to `namespaceSelector`                                                                               | `[]`                                                                        |
| namespaceSelector                                    | Declares the managed namespace using `matchLabels` and `matchExpressions`. Mutually exclusive to `namespaces`                                                       | `{}`                                                                        |
| nodeAgent.criSocket                                  | Container-runtime socket path mounted read-only into node-agent pods. When empty, the node's /run directory is mounted and the agent auto-detects the socket.       | `""`                                                                        |
| nodeAgent.enabled                                    | Enable node-hosted traffic-agent mode; also the client-side default unless `client.nodeAgent.enabled` is set. The namespace must admit privileged pods.             | `false`                                                                     |
| nodeSelector                                         | Define which `Node`s you want to the Traffic Manager to be deployed to.                                                                                             | `{}`                                                                        |
| podAnnotations                                       | Annotations for the Traffic Manager `Pod`                                                                                                                           | `{}`                                                                        |
| labels                                               | Common labels applied to all resources created by this chart                                                                                                        | `{}`                                                                        |
| podLabels                                            | Labels for the Traffic Manager `Pod`                                                                                                                                | `{}`                                                                        |
| podCIDRs                                             | Verbatim list of CIDRs that the cluster uses for pods. Only valid together with `podCIDRStrategy: environment`                                                      | `[]`                                                                        |
| podCIDRStrategy                                      | Define the strategy that the traffic-manager uses to discover what CIDRs the cluster uses for pods                                                                  | `auto`                                                                      |
| podSecurityContext                                   | The Kubernetes SecurityContext for the `Pod`                                                                                                                        | `{}`                                                                        |
| priorityClassName                                    | Name of the existing priority class to be used                                                                                                                      | `""`                                                                        |
| prometheus.dropClientLabel                           | Drop the `client` label from the traffic-manager's Prometheus metrics, e.g. for GDPR compliance.                                                                    | `false`                                                                     |
| prometheus.port                                      | The port of the traffic-manager's Prometheus metrics server. `0` disables the server.                                                                               | `0`                                                                         |
| quicTunnel.enabled                                   | Enable the traffic-manager's opt-in QUIC tunnel endpoint. Clients upgrade to it when reachable; the port-forwarded gRPC transport remains the default and fallback. | `false`                                                                     |
| quicTunnel.port                                      | UDP port the traffic-manager's QUIC listener binds to.                                                                                                              | `7778`                                                                      |
| quicTunnel.externalHost                              | Externally reachable host or IP advertised to clients. The QUIC endpoint is not advertised until this is set.                                                       | `""`                                                                        |
| quicTunnel.externalPort                              | Advertised UDP port when it differs from the Service port (`0` = same).                                                                                             | `0`                                                                         |
| quicTunnel.agentPort                                  | UDP port a traffic-agent's own QUIC listener binds to (sidecar and node-agent alike). Delivered to agents only when `quicTunnel.enabled` is true.                   | `7787`                                                                      |
| quicTunnel.service.create                            | Whether to create a Service for the QUIC endpoint.                                                                                                                  | `true`                                                                      |
| quicTunnel.service.type                              | The type of `Service` for the QUIC endpoint.                                                                                                                        | `LoadBalancer`                                                              |
| quicTunnel.service.nodePort                          | Fixed node port for the QUIC Service when `quicTunnel.service.type` is `NodePort`. `0` lets Kubernetes allocate one.                                                | `0`                                                                         |
| quicTunnel.service.annotations                       | Annotations to add to the QUIC `Service`.                                                                                                                           | `{}`                                                                        |
| quicTunnel.forwarder.podLabels                       | Labels to add to the quic-forwarder `Pod`.                                                                                                                          | `{}`                                                                        |
| quicTunnel.forwarder.replicas                        | Number of quic-forwarder replicas. The forwarder keeps no state that matters across a restart, so this can be scaled freely.                                       | `1`                                                                         |
| quicTunnel.forwarder.resources                       | Resource requests and limits for the quic-forwarder container. No CPU limit is set by default: throttling a packet relay is worse than letting it contend for CPU. | `{requests: {cpu: 500m, memory: 128Mi}, limits: {memory: 512Mi}}`           |
| rbac.only                                            | Only create the RBAC resources and omit the traffic-manger.                                                                                                         | `false`                                                                     |
| readinessProbe                                       | Define readinessProbe for the Traffic Manager.                                                                                                                       | `{}`                                                                        |
| replicaCount                                         | The number of traffic-manager replicas. Must be `1`.                                                                                                                | `1`                                                                         |
| resources                                            | Define resource requests and limits for the Traffic Manager.                                                                                                         | `{}`                                                                        |
| routeController.enabled                              | Deploy the route-controller DaemonSet. When unset, it is deployed when `image.registry` is `local` or starts with `localhost:`.                                     | unset                                                                       |
| routeController.image.name                           | The name of the route-controller image.                                                                                                                             | `route-controller`                                                          |
| routeController.image.pullPolicy                     | The pull policy of the route-controller image. Empty uses `image.pullPolicy`.                                                                                       | `""`                                                                        |
| routeController.image.registry                       | The registry of the route-controller image. Empty uses `image.registry`.                                                                                            | `""`                                                                        |
| routeController.logLevel                             | The log level of the route-controller. Empty uses `logLevel`.                                                                                                       | `""`                                                                        |
| routeController.serviceCIDRs                         | Service CIDRs that the route-controller blackholes at startup. When empty, it reads them from the ServiceCIDR API (Kubernetes 1.33 and later), or else blackholes the IPs of deleted services. | `[]`                                                                        |
| schedulerName                                        | Specify a scheduler for Traffic Manager `Pod` and hooks `Pod`.                                                                                                      |                                                                             |
| security.authentication.mode                         | How the traffic-manager treats caller authentication: `disabled`, `permissive` (validate tokens but never reject a call), or `enforcing` (reject calls without a valid token). | `enforcing`                                                                 |
| security.authentication.x509.enabled                 | Accept client certificates in `enforcing` mode, for clients whose kubeconfig credentials are a client certificate. No effect in other modes.                        | `true`                                                                      |
| security.authentication.x509.port                    | The container port of the traffic-manager's client-certificate TLS listener.                                                                                        | `8083`                                                                      |
| security.authorization.requiredGrant                 | The grant that a client needs to connect and attach: `portforward` (the `pods/portforward` grant), `telepresence` (the `telepresence.io` grants), or `any` (either one). | `any`                                                                       |
| securityContext                                      | The Kubernetes SecurityContext for the `Deployment`                                                                                                                 | `{"readOnlyRootFilesystem": true, "runAsNonRoot": true, "runAsUser": 1000}` |
| service.type                                         | The type of `Service` for the Traffic Manager.                                                                                                                      | `ClusterIP`                                                                 |
| startupProbe                                         | Define startupProbe for the Traffic Manager.                                                                                                                        | gRPC probe on `apiPort`                                                     |
| telepresenceAPI.port                                 | The port on agent's localhost where the Telepresence API server can be found                                                                                        |                                                                             |
| timeouts.agentArrival                                | The time that the traffic-manager will wait for the traffic-agent to arrive                                                                                         | `30s`                                                                       |
| tolerations                                          | Define tolerations for the Traffic Manager to ignore `Node` taints.                                                                                                 | `[]`                                                                        |
| usage.collectorAddress                               | The `host:port` of the anonymous usage report collector. When empty, reports are discarded.                                                                         | `usg.tada.se:443`                                                           |
| usage.enabled                                        | Whether the traffic-manager produces anonymous usage reports.                                                                                                       | `true`                                                                      |
| usage.insecure                                       | Dial the usage report collector without TLS.                                                                                                                        | `false`                                                                     |
| workloads.argoRollouts.enabled                       | Enable/Disable the argo-rollouts integration.                                                                                                                       | `false`                                                                     |
| workloads.deployments.enabled                        | Enable/Disable the support for Deployments.                                                                                                                         | `true`                                                                      |
| workloads.replicaSets.enabled                        | Enable/Disable the support for ReplicaSets.                                                                                                                         | `true`                                                                      |
| workloads.statefulSets.enabled                       | Enable/Disable the support for StatefulSets.                                                                                                                        | `true`                                                                      |

### RBAC

Telepresence requires a cluster for installation but restricted RBAC roles can
be used to give users access to create intercepts if they are not cluster
admins.

The chart gives you the ability to create these RBAC roles for your users and
give access to the entire cluster or restrict to certain namespaces.

You can also create a separate release for managing RBAC by setting
`Values.rbac.only: true`.

### Namespace-scoped traffic manager

Telepresence's Helm chart supports installing a Traffic Manager at the namespace scope.
You might want to do this if you have multiple namespaces, say representing multiple different environments, and would like their Traffic Managers to be isolated from one another.
To do this, set `managerRbac.namespaced=true` and `managerRbac.namespaces={a,b,c}` to manage namespaces `a`, `b` and `c`.

**NOTE** Do not install namespace-scoped traffic managers and a cluster-scoped traffic manager in the same cluster!

#### Namespace collision detection

The Telepresence Helm chart will try to prevent namespace-scoped Traffic Managers from managing the same namespaces.
It will do this by creating a ConfigMap, called `traffic-manager-claim`, in each namespace that a given install manages.

So, for example, suppose you install one Traffic Manager to manage namespaces `a` and `b`, as:

```bash
$ telepresence helm install --namespace a --set 'managerRbac.namespaced=true' --set 'managerRbac.namespaces={a,b}'
```

You might then attempt to install another Traffic Manager to manage namespaces `b` and `c`:

```bash
$ telepresence helm install --namespace c --set 'managerRbac.namespaced=true' --set 'managerRbac.namespaces={b,c}'
```

This would fail with an error:

```
Error: rendered manifests contain a resource that already exists. Unable to continue with install: ConfigMap "traffic-manager-claim" in namespace "b" exists and cannot be imported into the current release: invalid ownership metadata; annotation validation error: key "meta.helm.sh/release-namespace" must equal "c": current value is "a"
```

To fix this error, fix the overlap either by removing `b` from the first install, or from the second.

#### Pod CIDRs

The traffic manager is responsible for keeping track of what CIDRs the cluster uses for the pods. The Telepresence client uses this
information to configure the network so that it provides access to the pods. In some cases, the traffic-manager will not be able to retrieve
this information, or will do it in a way that is inefficient. To remedy this, the strategy that the traffic manager uses can be configured
using the `podCIDRStrategy`.

| Value          | Meaning                                                                                                                   |
| -------------- | ------------------------------------------------------------------------------------------------------------------------- |
| `auto`         | First try `nodePodCIDRs` and if that fails, try `coverPodIPs`                                                             |
| `coverPodIPs`  | Obtain all IPs from the `podIP` and `podIPs` of all `Pod` resource statuses and calculate the CIDRs needed to cover them. |
| `environment`  | Pick the CIDRs from the traffic manager's `POD_CIDRS` environment variable. Use `podCIDRs` to set that variable.          |
| `nodePodCIDRs` | Obtain the CIDRs from the`podCIDR` and `podCIDRs` of all `Node` resource specifications.                                  |

### Reaching the agent-injector webhook from outside the cluster

Telepresence injects the traffic-agent through a `MutatingWebhookConfiguration`. The Kubernetes API
server calls that webhook when a pod is created. By default the webhook is reached through the
in-cluster `agent-injector` Service. On some clusters the API server runs outside the pod network and
cannot reach that Service - a well known example is Amazon EKS with Calico, where the control plane is
not part of the cluster's virtual network. There, pods are created but never get a traffic-agent, and
intercepts silently fail.

When that happens you can expose the webhook directly and point the API server at it:

```yaml
agentInjector:
  service:
    type: NodePort
    nodePort: 32666
  certificate:
    # The hostname the API server will use to reach the webhook must be present in the
    # certificate's Subject Alternative Names.
    altNames:
      - my-node.example.com
  webhook:
    url: "https://my-node.example.com:32666/traffic-agent"
```

This exposes the `agent-injector` Service on a node port, adds the external hostname to the generated
certificate, and renders the webhook's `clientConfig` with `url` instead of `service`. The `url` host
must resolve to a node (or load balancer) that forwards to the node port, and must match one of the
`altNames`. Both DNS names and bare IP addresses are accepted in `altNames`; IP addresses become IP
SANs so a `url` such as `https://10.0.0.5:32666/traffic-agent` validates correctly.

To front the webhook on a standard port such as `443` (for example behind a `LoadBalancer`), set
`agentInjector.service.port: 443` and use a matching `webhook.url`. Do not set
`agentInjector.webhook.port` to a privileged port - that is the port the non-root traffic-manager
container binds, and it cannot bind ports below 1024. `agentInjector.service.port` only changes the
Service port; the Service still targets the container's unprivileged `https` port.

When the certificate is generated by Helm (the default `agentInjector.certificate.method=helm`) and you
add `altNames` while upgrading an existing release, also set `agentInjector.certificate.regenerate=true`
so the stored serving certificate is reissued with the new SANs; otherwise the old certificate (without
the external SAN) is kept and the TLS handshake fails. The `cert-manager` method reissues automatically.

Note that this makes the webhook reachable from outside the cluster. Restrict access to it
accordingly (for example with security groups or network policies).
