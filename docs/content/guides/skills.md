---
title: Skills
weight: 8
---

A skill is guidance that an agent loads when it needs it, such as how your issues are written. Give an agent skills in its config when several agents, or your own sessions, share the same guidance, instead of copying it into each prompt. This is newer than v0.3.0.

## Load a folder of skills

Keep each skill in a folder named after it, next to your spec. Every skill needs a `SKILL.md`, in the format its CLI reads:

```text
lab/
├── lab.cue
└── skills/
    ├── issue-format/
    │   ├── SKILL.md
    │   └── example.md
    └── pr-format/
        └── SKILL.md
```

Load them with `@embed` and give them to the agent. `skills` maps each skill's name to its files, by file name:

```cue
@extern(embed)

package lab

import "path"

_skills: _ @embed(glob=skills/*/*, type=text)

agents: "issue-triage": {
	skills: {for p, text in _skills {
		(path.Base(path.Dir(p))): (path.Base(p)): text
	}}
}
```

`glob` returns a map of each file's path to its text, so the comprehension turns `skills/issue-format/SKILL.md` into `skills: "issue-format": "SKILL.md"`. To give an agent only some of them, narrow the glob, such as `skills/issue-format/*`, or embed each file on its own:

```cue
agents: "issue-triage": skills: "issue-format": "SKILL.md": _ @embed(file=skills/issue-format/SKILL.md, type=text)
```

Apply the agent, or the fleet, for the change to reach `hl-agentd`:

```bash
hl agent apply issue-triage
```

## How an agent gets its skills

**Each run gets the skills its agent had when the run started.** `hl-agentd` writes them to a folder of the run's own on the host, under `state/skills/`, and deletes it when the run ends. An apply during a run reaches the next one. A skill you remove from the config is gone from the next run.

**Skills are mounted read-only, one folder per skill.** For Claude Code, `issue-format` is at `/root/.claude/skills/issue-format`, where it reads personal skills. The agent can't change its skills, and only gets its own: not those of other agents in the config.

**Skills in the image or the repository keep working.** Only the folders of your config's skills are mounted, so other skills in `/root/.claude/skills` and the repository's `.claude/skills` stay. A skill in the config hides one of the same name in the image.

## Limits

**Names must be plain.** Skill and file names become paths, so they can only use letters, digits, `.`, `_` and `-`, can't start with `.` and can't contain `..`. A skill can't have subfolders.

**`hl check` fails** when a skill has no `SKILL.md`, a name isn't plain, or a skill holds more than 256 KiB of text, all its files together.

**Skills are text.** Downloading skills and skills with scripts aren't supported.

> [!WARNING]
> A skill is an instruction to the agent. Review a change to it like a change to code, and keep secrets out: the agent can read it, and so can everyone who can read your spec or the fleet's `config/` folder.
