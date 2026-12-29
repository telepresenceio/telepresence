---
title: telepresence compose run
description: Run a one-off command on a service
hide_table_of_contents: true
---

Run a one-off command on a service

### Usage:
```
  telepresence compose run [flags] [services]
```

### Flags:
```
  -h, --help[=true|false]   help for run
```

### Compose flags:
```
      --env-file stringArray       Optional environment files
  -f, --file stringArray           Compose configuration files
      --profile stringArray        Profile to enable
      --project-directory string   Specify an alternate working directory (default: the path of the, first specified, Compose file)
      --project-name string        Project name
```

### Compose run flags:
```
      --build[=true|false]            Build image before starting container
      --cap-add list                  Add Linux capabilities
      --cap-drop list                 Drop Linux capabilities
  -d, --detach[=true|false]           Run container in background and print container ID
      --entrypoint string             Override the entrypoint of the image
  -e, --env stringArray               Set environment variables
      --env-from-file stringArray     Set environment variables from file
  -i, --interactive[=true|false]      Keep STDIN open even if not attached (default true)
  -l, --label stringArray             Add or override a label
      --name string                   Assign a name to the container
      --no-deps[=true|false]          Don't start linked services
      --no-recreate[=true|false]      If dependent containers already exist, don't recreate them, even if their configuration diverged
  -T, --no-tty[=true|false]           Disable pseudo-TTY allocation (default: auto-detected) (default true)
  -p, --publish stringArray           Publish a container's port(s) to the host
      --pull string                   Pull image before running (&quot;always&quot;|&quot;missing&quot;|&quot;never&quot;) (default &quot;policy&quot;)
  -q, --quiet[=true|false]            Don't print anything to STDOUT
      --quiet-build[=true|false]      Suppress progress output from the build process
      --quiet-pull[=true|false]       Pull without printing progress information
      --remove-orphans[=true|false]   Remove containers for services not defined in the Compose file
      --rm[=true|false]               Automatically remove the container when it exits
  -P, --service-ports[=true|false]    Run command with all service's ports enabled and mapped to the host
      --use-aliases[=true|false]      Use the service's network useAliases in the network(s) the container connects to
  -u, --user string                   Run as specified username or uid
  -v, --volume stringArray            Bind mount a volume
  -w, --workdir string                Working directory inside the container
```

### Global Flags:
```
      --config string     Path to the Telepresence configuration file
      --format string     Set the output format, supported values are 'json', 'yaml', 'json-stream', and 'default' (default &quot;default&quot;)
      --progress string   Set type of progress output (auto, tty, plain, json, quiet) (default &quot;auto&quot;)
      --use string        Match expression that uniquely identifies the daemon container
```
