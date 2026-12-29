---
title: telepresence compose version
description: Show the Docker Compose version information
hide_table_of_contents: true
---

Show the Docker Compose version information

### Usage:
```
  telepresence compose version [flags] [services]
```

### Flags:
```
  -h, --help[=true|false]   help for version
```

### Compose flags:
```
      --env-file stringArray       Optional environment files
  -f, --file stringArray           Compose configuration files
      --profile stringArray        Profile to enable
      --project-directory string   Specify an alternate working directory (default: the path of the, first specified, Compose file)
      --project-name string        Project name
```

### Compose version flags:
```
  -f, --format string        Format the output. Values: [pretty | json]. (Default: pretty)
      --short[=true|false]   Shows only Compose's version number
```

### Global Flags:
```
      --config string     Path to the Telepresence configuration file
      --progress string   Set type of progress output (auto, tty, plain, json, quiet) (default &quot;auto&quot;)
      --use string        Match expression that uniquely identifies the daemon container
```
