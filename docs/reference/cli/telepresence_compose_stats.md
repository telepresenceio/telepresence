---
title: telepresence compose stats
description: Display a live stream of container(s) resource usage statistics
hide_table_of_contents: true
---

Display a live stream of container(s) resource usage statistics

### Usage:
```
  telepresence compose stats [flags] [services]
```

### Flags:
```
  -h, --help[=true|false]   help for stats
```

### Compose flags:
```
      --env-file stringArray       Optional environment files
  -f, --file stringArray           Compose configuration files
      --profile stringArray        Profile to enable
      --project-directory string   Specify an alternate working directory (default: the path of the, first specified, Compose file)
      --project-name string        Project name
```

### Compose stats flags:
```
      --aggregate[=true|false]      Show one line per project, summing the resource usage of its containers (only 'table' and 'json' formats)
  -a, --all[=true|false]            Show all containers (default shows just running)
      --all-projects[=true|false]   Show the containers of all projects instead of the current one, with their project (only 'table' and 'json' formats)
      --format string               Format output using a custom template: 'table':            Print output in table format with column headers (default) 'table TEMPLATE':   Print output in table format using the given Go template 'json':             Print in JSON format 'TEMPLATE':         Print output using the given Go template. Refer to https://docs.docker.com/engine/cli/formatting/ for more information about formatting output with templates
      --no-stream[=true|false]      Disable streaming stats and only pull the first result
      --no-trunc[=true|false]       Do not truncate output
```

### Global Flags:
```
      --config string     Path to the Telepresence configuration file
      --progress string   Set type of progress output (auto, tty, plain, json, quiet) (default &quot;auto&quot;)
      --use string        Match expression that uniquely identifies the daemon container
```
