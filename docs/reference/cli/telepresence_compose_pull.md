---
title: telepresence compose pull
description: Pull service images
hide_table_of_contents: true
---

Pull service images

### Usage:
```
  telepresence compose pull [flags] [services]
```

### Flags:
```
  -h, --help[=true|false]   help for pull
```

### Compose flags:
```
      --env-file stringArray       Optional environment files
  -f, --file stringArray           Compose configuration files
      --profile stringArray        Profile to enable
      --project-directory string   Specify an alternate working directory (default: the path of the, first specified, Compose file)
      --project-name string        Project name
```

### Compose pull flags:
```
      --ignore-buildable[=true|false]       Ignore images that can be built
      --ignore-pull-failures[=true|false]   Pull what it can and ignores images with pull failures
      --include-deps[=true|false]           Also pull services declared as dependencies
      --policy string                       Apply pull policy (&quot;missing&quot;|&quot;always&quot;)
  -q, --quiet[=true|false]                  Pull without printing progress information
```

### Global Flags:
```
      --config string     Path to the Telepresence configuration file
      --format string     Set the output format, supported values are 'json', 'yaml', 'json-stream', and 'default' (default &quot;default&quot;)
      --progress string   Set type of progress output (auto, tty, plain, json, quiet) (default &quot;auto&quot;)
      --use string        Match expression that uniquely identifies the daemon container
```
