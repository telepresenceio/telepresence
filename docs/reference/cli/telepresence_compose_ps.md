---
title: telepresence compose ps
description: List containers
hide_table_of_contents: true
---

List containers

### Usage:
```
  telepresence compose ps [flags] [services]
```

### Flags:
```
  -h, --help[=true|false]   help for ps
```

### Compose flags:
```
      --env-file stringArray       Optional environment files
  -f, --file stringArray           Compose configuration files
      --profile stringArray        Profile to enable
      --project-directory string   Specify an alternate working directory (default: the path of the, first specified, Compose file)
      --project-name string        Project name
```

### Compose ps flags:
```
  -a, --all[=true|false]        Show all stopped containers (including those created by the run command)
      --filter string           Filter services by a property (supported filters: status)
      --format string           Format output using a custom template: 'table':            Print output in table format with column headers (default) 'table TEMPLATE':   Print output in table format using the given Go template 'json':             Print in JSON format 'TEMPLATE':         Print output using the given Go template. Refer to https://docs.docker.com/go/formatting/ for more information about formatting output with templates
      --no-trunc[=true|false]   Don't truncate output
      --orphans[=true|false]    Include orphaned services (not declared by project) (default true)
  -q, --quiet[=true|false]      Only display IDs
      --services[=true|false]   Display services
      --status stringArray      Filter services by status. Values: [paused | restarting | removing | running | dead | created | exited]
```

### Global Flags:
```
      --config string     Path to the Telepresence configuration file
      --progress string   Set type of progress output (auto, tty, plain, json, quiet) (default &quot;auto&quot;)
      --use string        Match expression that uniquely identifies the daemon container
```
