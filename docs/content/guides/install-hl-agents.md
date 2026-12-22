---
title: Install hl-agents
weight: 1
aliases:
  - /getting-started/installation/
---

Build an `hl` binary that includes hl-agents so `hl` can install and configure everything your hosts need. You build `hl` once on the machine you deploy from, and again when you upgrade.

If you already build a custom `hl` binary, follow [Add it to your own hl]({{< relref "/guides/add-to-your-own-hl" >}}) instead.

## Requirements

On the machine you deploy from:

- [Go](https://go.dev), at the version in [`go.mod`](https://github.com/pdeslaur/hl-agents/blob/main/go.mod) or newer, and Git.
- SSH access to the host, with a key in your SSH agent and the host in `~/.ssh/known_hosts`.

On the host:

- An amd64 machine with KVM, so `/dev/kvm` exists.
- A systemd distribution whose package manager provides `podman`, `crun-krun` and `git-core`. These docs use openSUSE MicroOS.
- Passwordless `sudo` for the user you connect as.

You also need a container image with your agent and the tools it uses, such as `git` and `gh`. hl-agents doesn't provide one.

## Build and install `hl`

This repository includes a `cmd/hl` binary with every standard `hl` module plus hl-agents:

1. Clone the repository:

   ```bash
   git clone https://github.com/pdeslaur/hl-agents.git
   cd hl-agents
   ```

2. Cross-compile and embed the on-host binaries:

   ```bash
   go generate ./cmd/hl
   ```

3. Build and install `hl`:

   ```bash
   go build -o hl ./cmd/hl
   sudo install hl /usr/local/bin/hl
   ```

**Don't skip `go generate`.** It cross-compiles the programs that `hl` installs on your hosts, including `hl-agentd` and `hl-agentctl`, and embeds them in the binary. Without them, `hl check` works but `hl` can't deploy them to a host unless you set [`dispatcher`]({{< relref "/reference/configuration#fleet" >}}).

**The embedded `hl-agentd` and `hl-agentctl` match your checkout.** To upgrade them, pull the new version, run `go generate ./cmd/hl` and `go build`, install `hl` again and apply your hosts.

## Next step

Write a spec and run an agent on a host in [Run your first agent]({{< relref "/quick-start/run-your-first-agent" >}}).
