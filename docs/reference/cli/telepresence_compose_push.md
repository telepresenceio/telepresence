---
title: telepresence compose push
description: Push service images
hide_table_of_contents: true
---

Push service images

### Usage:
```
  telepresence compose push [flags] [services]
```

### Flags:
```
  -h, --help[=true|false]   help for push
```

### Compose flags:
```
      --env-file stringArray       Optional environment files
  -f, --file stringArray           Compose configuration files
      --profile stringArray        Profile to enable
      --project-directory string   Specify an alternate working directory (default: the path of the, first specified, Compose file)
      --project-name string        Project name
```

### Compose push flags:
```
      --ignore-missing[=true|false]   Skip images that are not available locally instead of failing to push them
      --include-deps[=true|false]     Also push images of services declared as dependencies
  -q, --quiet[=true|false]            Push without printing progress information
```

### Global Flags:
```
      --config string     Path to the Telepresence configuration file
      --format string     Set the output format, supported values are 'json', 'yaml', 'json-stream', and 'default' (default &quot;default&quot;)
      --progress string   Set type of progress output (auto, tty, plain, json, quiet) (default &quot;auto&quot;)
      --use string        Match expression that uniquely identifies the daemon container
```
