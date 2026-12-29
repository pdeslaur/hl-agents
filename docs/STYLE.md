# Docs style guide

Follow these rules when you write or edit a page in `docs/content/`. They're modelled on the [Rex docs](https://www.superlogical.com/rex/docs/what-is-rex): match their style, but don't copy their text.

## Writing

- Open each page with one or two sentences that say what the thing is and when you need it.
- Write in the second person, present tense and active voice. Keep sentences short.
- Answer one question per page. Aim for about 400 words on Quick start, Learn, Reconcilers and Guides pages. Reference pages follow the length rule under [Sections](#sections).
- Say what happens by default before explaining how to change it.
- Start feature and caveat paragraphs with a bold sentence that states the point.
- State limits plainly, next to the feature they affect.
- Show one complete, working example before any detail or option list. Use tables for options and numbered lists for sequences.
- Define a term once, then use the same word everywhere. The [glossary](ARCHITECTURE.md#glossary) has the words to use, such as **reconciler** and **sweep**.
- Explain each fact in one place and link to it from everywhere else. Check facts against the code, not against another docs page.
- Leave out marketing words, "simply", "just" and "easy".
- Use placeholder names such as `srv01` and `example/app`, never real hosts.

## Sections

Every page except the [home page](content/_index.md) belongs to one of five sections:

| Section | Directory | Answers | Length |
|---|---|---|---|
| Quick start | `content/quick-start/` | How do I get a first run? | About 400 words |
| Learn | `content/learn/` | What is this, and why does it work this way? | About 400 words |
| Reconcilers | `content/reconcilers/` | What does this reconciler do with my repository? | About 400 words |
| Guides | `content/guides/` | How do I do this one task? | About 400 words |
| Reference | `content/reference/` | What exactly does this option or command do? | As long as the surface it covers |

### Page shapes

- **Home page**: Say what hl-agents is in a headline and one or two sentences, with a button to the quick start. Then give an overview in cards of one to three short sentences, each linking to the page that explains it. State a limit on the card it affects, and leave configuration to other pages.
- **Quick start**: State the end result in one or two sentences, list prerequisites, then give numbered steps with runnable commands and a minimal working config through to the first run. Don't teach concepts here — link to Learn for why things work and to Reference for options.
- **Learn**: Open with the problem or gap, introduce the concept and why it works this way, show one concise working example before any detail, and link to Reference for options. Order pages so a page never relies on a concept introduced later.
- **Reconcilers**: Every reconciler page has the same shape:
  1. What it does, in one sentence.
  2. The smallest working example.
  3. What it picks, and in what order.
  4. What it skips.
  5. What happens after the run.
  6. Links to its options and prompt variables in Reference.
- **Guides**: One task per page, titled how a reader searches for it. State the end result in one or two sentences, link to any Learn pages it assumes, give numbered steps with code, and show the complete working example. Link to Learn for concepts and to Reference for options instead of re-explaining them.
- **Reference**: Written by hand, with one entry per config option, CLI command or HTTP endpoint. State what it does, its default, valid values or errors, and link to Learn for the concept behind it. Keep prose brief and factual with no tutorial sections; length matches the options, commands or endpoints on the page rather than the 400-word target.

## Evergreen pages

Write every page so it stays true without anyone coming back to it. Describe what hl-agents does, not how or when it changed.

- Leave out version numbers and notes such as "newer than" or "since". The [changelog](../CHANGELOG.md) says which release added what.
- Leave out words that expire: "currently", "recently", "new", "no longer supported", "coming soon".
- Don't describe plans or missing features. State a limit as a fact, and remove it in the pull request that lifts it.
- Link to the source of a fact that changes on its own, such as a supported version, instead of copying it.
- When a pull request changes behavior, update every page that describes it in the same pull request.

`TestDocsAreEvergreen` in [`docs_test.go`](../internal/repotest/docs_test.go) fails on version numbers and on the most common of these words.

## Config options and examples

`TestDocsOptions` in [`docs_config_test.go`](../internal/repotest/docs_config_test.go) fails if a config option has no row in a `| Field |` table in Reference, or if a row has no option. Put the table directly under the heading of its definition, such as `` ## `#Agent` ``.

`TestDocsExamples` checks every `cue` block as `hl check` does. A block can be a whole file, or a fragment that starts with `workloads`, `modules`, `reconciler`, `prompt` or an option of `#Fleet`, such as `agents`. If a block leaves out required options on purpose, mark it as partial:

````markdown
```cue {partial=true}
agents: "issue-worker": clis: [{model: "claude-opus"}]
```
````

The mark doesn't show on the page. The test still fails if a partial block has an unknown option or a value of the wrong type.

## Links

Write internal links with `relref`, so a broken one fails the build:

```markdown
See [Why hl-agents]({{< relref "/learn/why-hl-agents" >}}).
```

The home page's buttons and cards can't use `relref`. Give their `link` a path from the site root without a leading slash, such as `learn/why-hl-agents/`: with the slash, the link breaks once deployed. No check covers these links, so open each one after you change it.

`relref` doesn't check headings. `TestDocsLinks` in [`docs_links_test.go`](../internal/repotest/docs_links_test.go) fails if a link points to a heading that doesn't exist, on the same page or another one.

`relref` doesn't follow Hugo aliases. When a page moves, update every `relref` that pointed to its old path, or the Hugo build fails.

## Adding, moving and deleting pages

Create a Markdown file in the directory of its section, with a `title` and a `weight` that sets its position. A guide goes in the folder of its group, such as `content/guides/set-up/`, and its `weight` sets its position in that group. A section shows up in the sidebar once its directory has a page. When you add the first page to a section, add an `_index.md` too, with a sentence or two about the section; its title and position are already set in [`hugo.yaml`](hugo.yaml).

Every published URL — including `/` and each section's `_index.md` — is listed in [`urls.txt`](urls.txt):

- **Adding a page**: add its URL (for example `/learn/reconcilers/`) to [`urls.txt`](urls.txt).
- **Moving or deleting a page**: move content instead of copying it, and delete the old page once nothing is left on it. Add the old URL to `aliases` in the front matter of the page that now answers the same question:

  ```yaml
  aliases:
    - /guides/finished-runs/
  ```

  Keep the old URL in [`urls.txt`](urls.txt) so the redirect stays protected, add the new URL if it is a new page, and update every `relref` pointing to the old path. Because aliases redirect pages rather than `#fragment` anchors, keep heading anchors unchanged where possible.

`TestDocsURLs` in [`docs_test.go`](../internal/repotest/docs_test.go) fails if a URL in [`urls.txt`](urls.txt) has no page or alias, if a page is missing from [`urls.txt`](urls.txt), if an alias matches an existing page, or if two pages claim the same alias.

## Previewing

You need [Hugo](https://gohugo.io), at the version in [`docs.yaml`](../.github/workflows/docs.yaml), and Go. You don't need Node.

```bash
cd docs
hugo server         # preview the site locally
hugo --gc --minify  # build it as CI does
```
