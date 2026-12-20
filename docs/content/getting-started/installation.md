---
title: Installation
weight: 2
---

hl-agents is compiled into the `hl` command, so you install it by building an `hl` binary that includes it. You do this once on the machine you deploy from, and again when you upgrade. `hl` then installs everything the host needs.

## Requirements

On the machine you deploy from:

- [Go](https://go.dev), at the version in [`go.mod`](https://github.com/pdeslaur/hl-agents/blob/main/go.mod) or newer, and Git.
- SSH access to the host, with a key in your SSH agent and the host in `~/.ssh/known_hosts`.

On the host:

- An amd64 machine with KVM, so `/dev/kvm` exists.
- A systemd distribution whose package manager provides `podman`, `crun-krun` and `git-core`. These docs use openSUSE MicroOS.
- Passwordless `sudo` for the user you connect as.

You also need a container image with your agent and the tools it uses, such as `git` and `gh`. hl-agents doesn't provide one.

## Build `hl` with the fleet module

This repository includes an `hl` binary with every standard `hl` module plus hl-agents:

```bash
git clone https://github.com/pdeslaur/hl-agents.git
cd hl-agents
go generate ./cmd/hl
go build -o hl ./cmd/hl
sudo install hl /usr/local/bin/hl
```

**Don't skip `go generate`.** It cross-compiles the programs that `hl` installs on your hosts, including `hl-agentd` and `hl-agentctl`, and embeds them in the binary. Without them, `hl check` works but `hl` can't deploy to a host.

**The embedded `hl-agentd` and `hl-agentctl` match your checkout.** To upgrade them, pull the new version, build `hl` again and apply your hosts.

## Add the module to your own `hl` binary

If you already build a custom `hl` binary, add hl-agents to it instead. In its Go module, run:

```bash
go get github.com/pdeslaur/hl-agents@latest
```

Then import the `standard` package next to the modules you already use:

```go
package main

import (
	"github.com/pdeslaur/hl/cli"
	_ "github.com/pdeslaur/hl/modules/standard"

	_ "github.com/pdeslaur/hl-agents/standard"
)

func main() { cli.Main() }
```

The import registers the `agents.fleet` module and the CUE package that your spec imports.

Your binary also has to embed `hl-agentd` and `hl-agentctl`, like it embeds `hl-agent`:

1. Add the two commands as tools, so that Go can build them from your module:

   ```bash
   go get -tool github.com/pdeslaur/hl-agents/cmd/hl-agentd
   go get -tool github.com/pdeslaur/hl-agents/cmd/hl-agentctl
   ```

2. Copy the `go:generate` lines for `hl-agentd` and `hl-agentctl` from [`cmd/hl/agentbin.go`](https://github.com/pdeslaur/hl-agents/blob/main/cmd/hl/agentbin.go) next to your own. They write to `bin/`, which must be in the files you pass to `hl.RegisterAgentBins`.
3. Run `go generate`, then build your binary as you normally do.

## Next step

Describe a host and run an agent on it in [Your First Agent]({{< relref "/getting-started/your-first-agent" >}}).
