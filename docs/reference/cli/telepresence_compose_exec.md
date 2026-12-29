---
title: telepresence compose exec
description: Execute a command in a running container
hide_table_of_contents: true
---

Execute a command in a running container

### Usage:
```
  telepresence compose exec [flags] [services]
```

### Flags:
```
  -h, --help[=true|false]   help for exec
```

### Compose flags:
```
      --env-file stringArray       Optional environment files
  -f, --file stringArray           Compose configuration files
      --profile stringArray        Profile to enable
      --project-directory string   Specify an alternate working directory (default: the path of the, first specified, Compose file)
      --project-name string        Project name
```

### Compose exec flags:
```
  -d, --detach[=true|false]       Detached mode: Run command in the background
  -e, --env stringArray           Set environment variables
      --index int                 Index of the container if service has multiple replicas
  -T, --no-tty[=true|false]       Disable pseudo-TTY allocation. By default 'docker compose exec' allocates a TTY. (default true)
      --privileged[=true|false]   Give extended privileges to the process
  -u, --user string               Run the command as this user
  -w, --workdir string            Path to workdir directory for this command
```

### Global Flags:
```
      --config string     Path to the Telepresence configuration file
      --format string     Set the output format, supported values are 'json', 'yaml', 'json-stream', and 'default' (default &quot;default&quot;)
      --progress string   Set type of progress output (auto, tty, plain, json, quiet) (default &quot;auto&quot;)
      --use string        Match expression that uniquely identifies the daemon container
```
