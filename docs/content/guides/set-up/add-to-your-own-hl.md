---
title: Add it to your own hl
weight: 2
aliases:
  - /guides/add-to-your-own-hl/
---

Add the `agents.fleet` module and its on-host binaries to a custom `hl` binary you already build. If you don't maintain your own `hl`, follow [Install hl-agents]({{< relref "/guides/set-up/install-hl-agents" >}}) instead.

## Add the module

1. Add `hl-agents` to your `hl` Go module:

   ```bash
   go get github.com/pdeslaur/hl-agents@latest
   ```

2. Import `github.com/pdeslaur/hl-agents/modules/standard` next to the modules you already use:

   ```go
   package main

   import (
   	"github.com/pdeslaur/hl/cli"
   	_ "github.com/pdeslaur/hl/modules/standard"

   	_ "github.com/pdeslaur/hl-agents/modules/standard"
   )

   func main() { cli.Main() }
   ```

   This import registers the `agents.fleet` module and the CUE package that your spec imports.

## Embed `hl-agentd` and `hl-agentctl`

Your binary also has to embed `hl-agentd` and `hl-agentctl`, like it embeds `hl-agent`:

1. Add both commands as tools so Go can build them from your module:

   ```bash
   go get -tool github.com/pdeslaur/hl-agents/cmd/hl-agentd
   go get -tool github.com/pdeslaur/hl-agents/cmd/hl-agentctl
   ```

2. Copy the `go:generate` lines for `hl-agentd` and `hl-agentctl` from [`cmd/hl/agentbin.go`](https://github.com/pdeslaur/hl-agents/blob/main/cmd/hl/agentbin.go) next to your own. They write to `bin/`, which must be in the files you pass to `hl.RegisterAgentBins`.

3. Run `go generate`, then build your binary as you normally do:

   ```bash
   go generate ./...
   go build ./...
   ```

**Don't skip embedding.** Without the embedded binaries, `hl check` succeeds but `hl` doesn't install `hl-agentd` or `hl-agentctl` on the host, and removes them if an earlier apply installed them.

## Next step

Write a spec and run an agent on a host in [Run your first agent]({{< relref "/quick-start/run-your-first-agent" >}}).
