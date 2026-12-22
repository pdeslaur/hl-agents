# Docs style guide

Follow these rules when you write or edit a page in `docs/content/`. They're modelled on the [Rex docs](https://www.superlogical.com/rex/docs/what-is-rex): match their style, but don't copy their text.

## Writing

- Open each page with one or two sentences that say what the thing is and when you need it.
- Write in the second person, present tense and active voice. Keep sentences short.
- Put one topic on each page. Say what happens by default before explaining how to change it.
- Start feature and caveat paragraphs with a bold sentence that states the point.
- State limits plainly, next to the feature they affect.
- Show a complete, working example before listing options. Use tables for options and numbered lists for sequences.
- Define a term once, then use the same word everywhere.
- Link to the page that covers a detail instead of repeating it.
- Leave out marketing words, "simply", "just" and "easy".
- Use placeholder names such as `srv01` and `example/app`, never real hosts.

## Evergreen pages

Write every page so it stays true without anyone coming back to it. Describe what hl-agents does, not how or when it changed.

- Leave out version numbers and notes such as "newer than" or "since". The [changelog](../CHANGELOG.md) says which release added what.
- Leave out words that expire: "currently", "recently", "new", "no longer supported", "coming soon".
- Don't describe plans or missing features. State a limit as a fact, and remove it in the pull request that lifts it.
- Link to the source of a fact that changes on its own, such as a supported version, instead of copying it.
- When a pull request changes behavior, update every page that describes it in the same pull request.

`TestDocsAreEvergreen` in [`docs_test.go`](../docs_test.go) fails on version numbers and on the most common of these words.

## Links

Write internal links with `relref`, so a broken one fails the build:

```markdown
See [What's hl-agents]({{< relref "/getting-started/what-is-hl-agents" >}}).
```

## Adding a page

Create a Markdown file in the directory of its sidebar group, with a `title` and a `weight` that sets its position:

| Group | Directory |
|---|---|
| Getting Started | `content/getting-started/` |
| Guides | `content/guides/` |
| Security | `content/security/` |
| Reference | `content/reference/` |

A group shows up once its directory exists. When you add the first page, add an `_index.md` too, with a sentence or two about the group. Its title and position are already set in `hugo.yaml`.

## Previewing

You need [Hugo](https://gohugo.io), at the version in [`docs.yaml`](../.github/workflows/docs.yaml), and Go. You don't need Node.

```bash
cd docs
hugo server         # preview the site locally
hugo --gc --minify  # build it as CI does
```
