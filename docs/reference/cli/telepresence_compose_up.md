---
title: telepresence compose up
description: Create and start containers
hide_table_of_contents: true
---

Create and start containers

### Usage:
```
  telepresence compose up [flags] [services]
```

### Flags:
```
  -h, --help[=true|false]   help for up
```

### Compose flags:
```
      --env-file stringArray       Optional environment files
  -f, --file stringArray           Compose configuration files
      --profile stringArray        Profile to enable
      --project-directory string   Specify an alternate working directory (default: the path of the, first specified, Compose file)
      --project-name string        Project name
```

### Compose up flags:
```
      --abort-on-container-exit[=true|false]      Stops all containers if any container was stopped. Incompatible with -d
      --abort-on-container-failure[=true|false]   Stops all containers if any container exited with failure. Incompatible with -d
      --always-recreate-deps[=true|false]         Recreate dependent containers. Incompatible with --no-recreate.
      --attach stringArray                        Restrict attaching to the specified services. Incompatible with --attach-dependencies.
      --attach-dependencies[=true|false]          Automatically attach to log output of dependent services
      --build[=true|false]                        Build images before starting containers
  -d, --detach[=true|false]                       Detached mode: Run containers in the background
      --exit-code-from string                     Return the exit code of the selected service container. Implies --abort-on-container-exit
      --force-recreate[=true|false]               Recreate containers even if their configuration and image haven't changed
      --menu[=true|false]                         Enable interactive shortcuts when running attached. Incompatible with --detach. Can also be enable/disable by setting COMPOSE_MENU environment var.
      --no-attach stringArray                     Do not attach (stream logs) to the specified services
      --no-build[=true|false]                     Don't build an image, even if it's policy
      --no-color[=true|false]                     Produce monochrome output
      --no-deps[=true|false]                      Don't start linked services
      --no-log-prefix[=true|false]                Don't print prefix in logs
      --no-recreate[=true|false]                  If containers already exist, don't recreate them. Incompatible with --force-recreate.
      --no-start[=true|false]                     Don't start the services after creating them
      --pull string                               Pull image before running (&quot;always&quot;|&quot;missing&quot;|&quot;never&quot;) (default &quot;policy&quot;)
      --quiet-build[=true|false]                  Suppress the build output
      --quiet-pull[=true|false]                   Pull without printing progress information
      --remove-orphans[=true|false]               Remove containers for services not defined in the Compose file
  -V, --renew-anon-volumes[=true|false]           Recreate anonymous volumes instead of retrieving data from the previous containers
      --scale uint32                              Scale SERVICE to NUM instances. Overrides the scale setting in the Compose file if present.
  -t, --timeout int                               Use this timeout in seconds for container shutdown when attached or when containers are already running
      --timestamps[=true|false]                   Show timestamps
      --wait[=true|false]                         Wait for services to be running|healthy, streaming their logs unless --detach is set
      --wait-timeout int                          Maximum duration in seconds to wait for the project to be running|healthy
  -w, --watch[=true|false]                        Watch source code and rebuild/refresh containers when files are updated.
  -y, --yes[=true|false]                          Assume &quot;yes&quot; as answer to all prompts and run non-interactively
```

### Global Flags:
```
      --config string     Path to the Telepresence configuration file
      --format string     Set the output format, supported values are 'json', 'yaml', 'json-stream', and 'default' (default &quot;default&quot;)
      --progress string   Set type of progress output (auto, tty, plain, json, quiet) (default &quot;auto&quot;)
      --use string        Match expression that uniquely identifies the daemon container
```
