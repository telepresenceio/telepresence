---
title: telepresence list
description: List current intercepts
hide_table_of_contents: true
---

List current intercepts

### Usage:
```
  telepresence list [flags]
```

### Flags:
```
  -a, --agents[=true|false]         with installed agents only
      --debug[=true|false]          include debugging information
  -h, --help[=true|false]           help for list
  -g, --ingests[=true|false]        ingests
  -i, --intercepts[=true|false]     intercepts
  -n, --namespace string            If present, the namespace scope for this CLI request
  -r, --replacements[=true|false]   replacements
  -t, --wiretaps[=true|false]       wiretaps
```

### Global Flags:
```
      --config string     Path to the Telepresence configuration file
      --format string     Set the output format, supported values are 'json', 'yaml', 'json-stream', and 'default' (default &quot;default&quot;)
      --progress string   Set type of progress output (auto, tty, plain, json, quiet) (default &quot;auto&quot;)
      --use string        Match expression that uniquely identifies the daemon container
```
