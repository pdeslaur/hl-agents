---
title: hl-agents
layout: hextra-home
---

{{< hextra/hero-headline >}}
Coding agents in microVMs, on hardware you own
{{< /hextra/hero-headline >}}

{{< hextra/hero-subtitle style="max-width: 52rem; margin: 1rem 0 2rem; text-wrap: pretty" >}}
hl-agents runs each AI agent task in its own short-lived KVM microVM, so agents can work on your repositories unattended without reaching your host or local network. You declare your agents in CUE, and [`hl`](https://github.com/pdeslaur/hl) installs and runs everything on your host.
{{< /hextra/hero-subtitle >}}

{{< hextra/hero-button text="Run your first agent" link="quick-start/run-your-first-agent/" style="margin: 0 1rem 1rem 0" >}} [Learn more]({{< relref "/learn/why-hl-agents" >}})

{{< hextra/feature-grid style="margin-top: 2rem" >}}
  {{< hextra/feature-card icon="chip" title="A microVM per run" link="learn/how-a-run-works/" subtitle="Each run has its own kernel. A run on a repository starts from a fresh clone." >}}
  {{< hextra/feature-card icon="shield-check" title="No route to your LAN" link="learn/what-an-agent-can-reach/" subtitle="A proxy refuses private and Tailscale addresses. The public internet is open by default, so an agent can send anything it reads there." >}}
  {{< hextra/feature-card icon="key" title="GitHub tokens per run" link="guides/configure-agents/let-an-agent-push/" subtitle="A run gets no GitHub token by default. Turn tokens on, and each run gets a short-lived one, with no personal access token to store." >}}
  {{< hextra/feature-card icon="refresh" title="Agents that find work" link="reconcilers/how-reconcilers-work/" subtitle="A reconciler picks up GitHub issues, pull requests that need a fix or a review, a broken default branch, or folders to audit." >}}
  {{< hextra/feature-card icon="clock" title="Limits on every agent" link="learn/what-limits-a-run/" subtitle="By default, an agent starts at most 10 runs in any 24 hours, and each run can take 30 minutes." >}}
  {{< hextra/feature-card icon="terminal" title="Runs you can watch" link="guides/set-up/watch-runs-in-rex/" subtitle="Each run opens in a Rex terminal session, so you can follow the agent as it works." >}}
{{< /hextra/feature-grid >}}
