---
title: Add skills
weight: 3
aliases:
  - /guides/add-skills/
  - /guides/skills/
---

Give an agent a skill from your config, such as how your issues are written. A skill is guidance that the agent loads when it needs it, so several agents can share it without a copy in each prompt.

This guide assumes [How a run works]({{< relref "/learn/how-a-run-works" >}}).

## Before you start

- **A host with a fleet.** See [Run your first agent]({{< relref "/quick-start/run-your-first-agent" >}}).
- **Model credentials on the host.** The agent in this guide works unattended, so it needs a file to mount with [`oauth`]({{< relref "/reference/agent#oauthmount" >}}).

## Add a skill

1. Next to your spec, create a folder named after the skill, with a `SKILL.md` in it:

   ```text
   lab/
   ├── lab.cue
   └── skills/
       └── issue-format/
           └── SKILL.md
   ```

   In `SKILL.md`, say when to use the skill, then what to do:

   ```markdown
   ---
   name: issue-format
   description: How to write a GitHub issue. Use it whenever you draft or edit one.
   ---

   Start with one sentence that states the problem.
   End with a "Done when" checklist.
   ```

   > [!WARNING]
   > A skill is an instruction to the agent. Review a change to it like a change to code, and keep secrets out: the agent can read it, and so can everyone who can read your spec or the fleet's `config/` folder.

2. In `lab.cue`, load the folder with `@embed` and give it to the agent with [`skills`]({{< relref "/reference/agent#skills" >}}):

   ```cue
   @extern(embed)

   package lab

   import (
   	"path"

   	"github.com/pdeslaur/hl"
   	"github.com/pdeslaur/hl/schema"
   	"github.com/pdeslaur/hl-agents/modules/fleet"
   )

   hl.#Lab

   _skills: _ @embed(glob=skills/*/*, type=text)

   hosts: srv01: {
   	platform: schema.#MicroOS & {arch: "amd64"}
   	ssh: host: "srv01.example.com"
   	modules: "fleet": fleet.#Fleet & {
   		agents: "issue-triage": {
   			clis: [{
   				cli:     "claude"
   				image:   "ghcr.io/example/agent-claude:latest"
   				command: ["claude", "--dangerously-skip-permissions", "-p"]
   				oauth: {
   					hostPath:  "/var/lib/hl-agents/oauth/claude.json"
   					guestPath: "/root/.claude/.credentials.json"
   				}
   			}]
   			prompt: "Draft an issue about a gap in the README. Print it, and name the skills you used."
   			repos:  ["example/app"]
   			skills: {for p, text in _skills {
   				(path.Base(path.Dir(p))): (path.Base(p)): text
   			}}
   		}
   	}
   }
   ```

   This gives the agent every skill in `skills/`. To give it only one, narrow the glob, such as `skills/issue-format/*`.

   For `agy`, set `cli: "agy"` and the [`command` for your image]({{< relref "/guides/configure-agents/use-agy#choose-the-command" >}}), and change `image` and `oauth` as in [Use agy]({{< relref "/guides/configure-agents/use-agy" >}}). `skills` stays the same.

3. Check the spec and apply the host:

   ```bash
   hl check
   hl host apply srv01
   ```

4. Start a run with the agent's `prompt`, on the host:

   ```bash
   sudo -u agents /var/lib/hl-agents/bin/hl-agentctl reconcile issue-triage
   ```

5. When the command returns, [open the run's session in Rex]({{< relref "/guides/set-up/watch-runs-in-rex" >}}). The agent's answer names `issue-format`, and its draft ends with a "Done when" checklist.

## Where the agent finds its skills

Each skill is a read-only folder in the microVM, where the agent's `cli` looks for skills:

| `cli` | Folder |
|---|---|
| `"claude"` | `/root/.claude/skills/<name>` |
| `"agy"` | `/root/.gemini/antigravity-cli/skills/<name>` |

If a skill is missing, check that its files are directly in `skills/<name>/`. The glob leaves out files in deeper folders, and `hl check` doesn't report them.

For the limits on names and size, and when a change reaches a run, see [Skills]({{< relref "/reference/agent#skills" >}}) in the agent reference.
