---
title: Install hl-agents
weight: 1
aliases:
  - /guides/install-hl-agents/
  - /getting-started/installation/
---

Build an `hl` binary that includes hl-agents so `hl` can install and configure everything your hosts need. You build `hl` once on the machine you deploy from, and again when you upgrade.

If you already build a custom `hl` binary, follow [Add it to your own hl]({{< relref "/guides/set-up/add-to-your-own-hl" >}}) instead.

## Requirements

On the machine you deploy from:

- [Go](https://go.dev), at the version in [`go.mod`](https://github.com/pdeslaur/hl-agents/blob/main/go.mod) or newer, and Git.
- SSH access to the host, with a key in your SSH agent and the host in `~/.ssh/known_hosts`.

On the host:

- An amd64 machine with KVM, so `/dev/kvm` exists.
- A systemd distribution whose package manager provides `podman` 5.5 or later, `crun-krun` 1.29 or later, `passt` and `git-core`. These docs use openSUSE MicroOS.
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

**Don't skip `go generate`.** It cross-compiles the programs that `hl` installs on your hosts, including `hl-agentd` and `hl-agentctl`, and embeds them in the binary. Without them, `hl check` works but `hl` doesn't install them on a host.

**The embedded `hl-agentd` and `hl-agentctl` match your checkout.** To upgrade them, pull the new version, run `go generate ./cmd/hl` and `go build`, install `hl` again and apply your hosts.

## Update a host's network

**Podman can't replace a network in use.** When an update changes the microVMs' network, apply it while no agent is running. `hl host plan` then lists `hl-agents.network`. Otherwise, the old network stays and agents can't connect to anything.

1. Stop `hl-agentd` on the host, so that no run starts. `3000` is the fleet's [`uid`]({{< relref "/reference/fleet#fleet" >}}):

   ```bash
   sudo -u agents env XDG_RUNTIME_DIR=/run/user/3000 \
     systemctl --user stop hl-agentd
   ```

2. Wait for the runs to finish. Repeat this until it lists only `hl-agents-proxy`:

   ```bash
   sudo -u agents env XDG_RUNTIME_DIR=/run/user/3000 podman ps --all
   ```

   With `hl-agentd` stopped, nothing ends a run at its `ttl` or closes an interactive one. Exit those agents yourself, or [stop them]({{< relref "/guides/fix-problems/stop-a-stuck-agent" >}}).

3. Apply the host from your machine, which starts `hl-agentd` again:

   ```bash
   hl host apply srv01
   ```

   If `hl` asks to reboot, decline. Reboot the host yourself, repeat steps 1 and 2, then apply again: `hl-agentd` starts with the host.

**If a run was going, recreate the network yourself.** Repeat steps 1 and 2, then restart the network, the proxy and `hl-agentd`:

```bash
sudo -u agents env XDG_RUNTIME_DIR=/run/user/3000 \
  systemctl --user restart hl-agents-network hl-agents-proxy hl-agentd
```

## Next step

Write a spec and run an agent on a host in [Run your first agent]({{< relref "/quick-start/run-your-first-agent" >}}).
