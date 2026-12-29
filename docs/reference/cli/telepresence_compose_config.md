---
title: telepresence compose config
description: Parse, resolve and render compose file in canonical format
hide_table_of_contents: true
---

Parse, resolve and render compose file in canonical format

### Usage:
```
  telepresence compose config [flags] [services]
```

### Flags:
```
  -h, --help[=true|false]   help for config
```

### Compose flags:
```
      --env-file stringArray       Optional environment files
  -f, --file stringArray           Compose configuration files
      --profile stringArray        Profile to enable
      --project-directory string   Specify an alternate working directory (default: the path of the, first specified, Compose file)
      --project-name string        Project name
```

### Compose config flags:
```
      --environment[=true|false]             Print environment used for interpolation.
      --format string                        Format the output. Values: [yaml | json]
      --hash string                          Print the service config hash, one per line.
      --images[=true|false]                  Print the image names, one per line.
      --lock-image-digests[=true|false]      Produces an override file with image digests
      --models[=true|false]                  Print the model names, one per line.
      --networks[=true|false]                Print the network names, one per line.
      --no-consistency[=true|false]          Don't check model consistency - warning: may produce invalid Compose output
      --no-env-resolution[=true|false]       Don't resolve service env files
      --no-interpolate[=true|false]          Don't interpolate environment variables
      --no-normalize[=true|false]            Don't normalize compose model
      --no-path-resolution[=true|false]      Don't resolve file paths
  -o, --output string                        Save to file (default to stdout)
      --profiles[=true|false]                Print the profile names, one per line.
  -q, --quiet[=true|false]                   Only validate the configuration, don't print anything
      --resolve-image-digests[=true|false]   Pin image tags to digests
      --services[=true|false]                Print the service names, one per line.
      --variables[=true|false]               Print model variables and default values.
      --volumes[=true|false]                 Print the volume names, one per line.
```

### Global Flags:
```
      --config string     Path to the Telepresence configuration file
      --progress string   Set type of progress output (auto, tty, plain, json, quiet) (default &quot;auto&quot;)
      --use string        Match expression that uniquely identifies the daemon container
```
