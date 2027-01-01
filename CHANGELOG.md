# Changelog

## [0.10.0](https://github.com/pdeslaur/hl-agents/compare/v0.9.1...v0.10.0) (2027-01-01)


### Features

* **fleet:** get agents' identities from the normal SPIRE socket ([#541](https://github.com/pdeslaur/hl-agents/issues/541)) ([25f8da7](https://github.com/pdeslaur/hl-agents/commit/25f8da7984e85c06be3c7e7d0e89c6f03f76d92b)), refs [#537](https://github.com/pdeslaur/hl-agents/issues/537)

## [0.9.1](https://github.com/pdeslaur/hl-agents/compare/v0.9.0...v0.9.1) (2027-01-01)


### Bug Fixes

* **githubauth:** pick hl-agentd's own SPIRE identity by name ([#538](https://github.com/pdeslaur/hl-agents/issues/538)) ([d5706c3](https://github.com/pdeslaur/hl-agents/commit/d5706c3fa03b0ef314b50774238ef05b8edf2771)), refs [#536](https://github.com/pdeslaur/hl-agents/issues/536)

## [0.9.0](https://github.com/pdeslaur/hl-agents/compare/v0.8.0...v0.9.0) (2026-12-31)


### Features

* **discovery:** queue a broken default branch as soon as its checks end ([#529](https://github.com/pdeslaur/hl-agents/issues/529)) ([ca599f8](https://github.com/pdeslaur/hl-agents/commit/ca599f819e0f64a203ad24b627d7cdec62082adf)), refs [#526](https://github.com/pdeslaur/hl-agents/issues/526)
* **fleet:** add an option for how many runs an agent can have at once ([#520](https://github.com/pdeslaur/hl-agents/issues/520)) ([4bad71e](https://github.com/pdeslaur/hl-agents/commit/4bad71e191c8fc7834e1e2d7e3088d3cbfc49059)), refs [#517](https://github.com/pdeslaur/hl-agents/issues/517)
* **githubPaths:** support per-repo path patterns ([#522](https://github.com/pdeslaur/hl-agents/issues/522)) ([58503c6](https://github.com/pdeslaur/hl-agents/commit/58503c66dfab9ba91893247f283bcfa5419ae840)), refs [#521](https://github.com/pdeslaur/hl-agents/issues/521)
* **reconcile:** add a githubBranch reconciler that fixes a broken default branch ([#528](https://github.com/pdeslaur/hl-agents/issues/528)) ([35feb3b](https://github.com/pdeslaur/hl-agents/commit/35feb3b7aa4e8bc2c28eda3ad4fbed384ec2edbf))


### Bug Fixes

* **githubissues:** make looking for answers safe while a run asks a question ([#519](https://github.com/pdeslaur/hl-agents/issues/519)) ([671012b](https://github.com/pdeslaur/hl-agents/commit/671012b5223d99a2e83e0608705eb43c90ded130))
* **hl-agentd:** refuse invalid path patterns before looking for work ([#504](https://github.com/pdeslaur/hl-agents/issues/504)) ([bbe18b6](https://github.com/pdeslaur/hl-agents/commit/bbe18b6d2e3dbef3032eebfe916a31648c6b68d2))
* **runner:** switch krun microVMs from TSI to passt so loopback :0 listeners work ([#531](https://github.com/pdeslaur/hl-agents/issues/531)) ([7cf9705](https://github.com/pdeslaur/hl-agents/commit/7cf9705733d0e712431ca894479fe218d5d967bd)), refs [#530](https://github.com/pdeslaur/hl-agents/issues/530)
* **worktree:** let runs on one repository take turns to update its mirror ([#518](https://github.com/pdeslaur/hl-agents/issues/518)) ([e2245e3](https://github.com/pdeslaur/hl-agents/commit/e2245e3b35e5bfd37545d233509689437cfc2489))

## [0.8.0](https://github.com/pdeslaur/hl-agents/compare/v0.7.0...v0.8.0) (2026-12-29)


### Features

* **agy:** open agy's interface when command has no -p ([#402](https://github.com/pdeslaur/hl-agents/issues/402)) ([ab990b5](https://github.com/pdeslaur/hl-agents/commit/ab990b56889667f5d94411d856fc9c82495c7b46)), refs [#394](https://github.com/pdeslaur/hl-agents/issues/394)
* **agy:** support hl agent run and resume ([#403](https://github.com/pdeslaur/hl-agents/issues/403)) ([427bd1a](https://github.com/pdeslaur/hl-agents/commit/427bd1acc7ee5d5b300c81412fef4bbbdc7bb290))
* **claude:** skip permission prompts by default ([#397](https://github.com/pdeslaur/hl-agents/issues/397)) ([bb44d96](https://github.com/pdeslaur/hl-agents/commit/bb44d96b5f2f09208625d9960f76215595802389)), refs [#396](https://github.com/pdeslaur/hl-agents/issues/396)
* **dispatcher:** close shared sessions by their tabs alone ([#489](https://github.com/pdeslaur/hl-agents/issues/489)) ([c3d5d43](https://github.com/pdeslaur/hl-agents/commit/c3d5d439163d2e3d9262329ad0cd178bbcfcddc2))
* **dispatcher:** open one Rex session per repository ([#488](https://github.com/pdeslaur/hl-agents/issues/488)) ([c57686b](https://github.com/pdeslaur/hl-agents/commit/c57686b45c3a87f9705d63977ed5cbce4d8cea3b))
* **dispatcher:** show what each run worked on ([#487](https://github.com/pdeslaur/hl-agents/issues/487)) ([eab0475](https://github.com/pdeslaur/hl-agents/commit/eab04757f8fde92948ec553221ebb4c9ba6f9978))
* **fleet:** add agentIdentities, a SPIFFE identity for each agent ([#433](https://github.com/pdeslaur/hl-agents/issues/433)) ([26bb52d](https://github.com/pdeslaur/hl-agents/commit/26bb52d74a07ae255de18975fbf998665c48dfeb)), refs [#417](https://github.com/pdeslaur/hl-agents/issues/417)
* **githubauth:** get one agent's JWT-SVID from SPIRE ([#423](https://github.com/pdeslaur/hl-agents/issues/423)) ([c416d0b](https://github.com/pdeslaur/hl-agents/commit/c416d0b98f0aed634a41c33af62515d0e23dda45))
* **githubauth:** name the agent in each request for its GitHub token ([#422](https://github.com/pdeslaur/hl-agents/issues/422)) ([2210cdf](https://github.com/pdeslaur/hl-agents/commit/2210cdf0093d460dbc9477eeabfb59d7a47a1650))


### Bug Fixes

* **dispatcher:** let agents run the MCP tools on SELinux hosts ([#401](https://github.com/pdeslaur/hl-agents/issues/401)) ([e6a704a](https://github.com/pdeslaur/hl-agents/commit/e6a704a3b0e8b30c326dc09ba184438110131745))
* **fleet:** refuse an stsIdentity that another agent keeps on the host ([#414](https://github.com/pdeslaur/hl-agents/issues/414)) ([ee568e3](https://github.com/pdeslaur/hl-agents/commit/ee568e37e12249e0eec87c781f56bac3aee81d30)), refs [#408](https://github.com/pdeslaur/hl-agents/issues/408)
* **runner:** run rex through the Rex client's own code ([#420](https://github.com/pdeslaur/hl-agents/issues/420)) ([0ef6d78](https://github.com/pdeslaur/hl-agents/commit/0ef6d78b805e8a130e740439f40078022e2974b9))
* **usage:** refuse oversized usage reports and model lists ([#459](https://github.com/pdeslaur/hl-agents/issues/459)) ([124bd02](https://github.com/pdeslaur/hl-agents/commit/124bd02aca3b528f2293c50d488415c7a7ba3b70))

## [0.7.0](https://github.com/pdeslaur/hl-agents/compare/v0.6.0...v0.7.0) (2026-12-25)


### ⚠ BREAKING CHANGES

* an agent can't have both a `schedule` and a `reconciler`. Remove `schedule` from agents with a `reconciler`, and limit how often they run with `rateLimits`, such as `rateLimits: [{limit: 1, per: "6h"}]` instead of `schedule: "6h"`. An agent with a `reconciler` and no `schedule`, which only started by hand before, now starts on its own. Apply agents that are deployed on their own again with `hl agent apply`: those with both settings start no runs until then.
* an agent's `trigger` is now called `reconciler`. Rename it in your spec, such as `trigger: githubIssues: label: "agent"` to `reconciler: githubIssues: label: "agent"`. In CUE, `#Trigger` is now `#Reconciler`, and `#GitHubIssuesTrigger`, `#GitHubPRsTrigger`, `#GitHubReviewsTrigger` and `#GitHubPathsTrigger` end in `Reconciler` too. Apply agents that are deployed on their own again with `hl agent apply`: they start no runs until then. In `GET /agents`, `reconciler` replaces `trigger`, and log messages say reconciler instead of trigger.
* dailyCap is replaced by rateLimits. Convert `dailyCap: 10` to `rateLimits: [{limit: 10, per: "24h"}]`, which is also the default. Apply agents that are deployed on their own again with `hl agent apply`: they start no runs until then. In `GET /agents`, rateLimitUse replaces usedToday.
* the import path github.com/pdeslaur/hl-agents/standard is now github.com/pdeslaur/hl-agents/modules/standard. Update the import in your own hl binary when you upgrade.

### Features

* accept events about issues and pull requests on a socket of their own ([#384](https://github.com/pdeslaur/hl-agents/issues/384)) ([3632ca7](https://github.com/pdeslaur/hl-agents/commit/3632ca7e7d7cf3a800874384d379932fca6a1719)), closes [#378](https://github.com/pdeslaur/hl-agents/issues/378)
* add github-events, a receiver that checks GitHub's webhooks ([#383](https://github.com/pdeslaur/hl-agents/issues/383)) ([442c2d1](https://github.com/pdeslaur/hl-agents/commit/442c2d1d692d8145533abbf409308eeb655ac8d1)), closes [#380](https://github.com/pdeslaur/hl-agents/issues/380)
* keep answers and lookups fast when GitHub is polled less often ([#382](https://github.com/pdeslaur/hl-agents/issues/382)) ([bca3c69](https://github.com/pdeslaur/hl-agents/commit/bca3c69ead0ea42aa76d8cd81af3ae99fdc55d24)), closes [#377](https://github.com/pdeslaur/hl-agents/issues/377)
* let a fleet accept GitHub events, with a guide to deploy them ([#389](https://github.com/pdeslaur/hl-agents/issues/389)) ([873f924](https://github.com/pdeslaur/hl-agents/commit/873f924b933b9a03a4b86cb5233f37cdebb0246d))
* limit an agent's runs with rateLimits instead of dailyCap ([#372](https://github.com/pdeslaur/hl-agents/issues/372)) ([5b25294](https://github.com/pdeslaur/hl-agents/commit/5b2529481d40c63b59a6c886507d176e90c8553b)), closes [#369](https://github.com/pdeslaur/hl-agents/issues/369)
* react to failed CI, pushes and answers as soon as their events arrive ([#387](https://github.com/pdeslaur/hl-agents/issues/387)) ([b862cfb](https://github.com/pdeslaur/hl-agents/commit/b862cfbbac51ba1e924e6589c6ce50d4f5cbc20a)), closes [#379](https://github.com/pdeslaur/hl-agents/issues/379)
* rename an agent's trigger to reconciler ([#374](https://github.com/pdeslaur/hl-agents/issues/374)) ([a9d7c44](https://github.com/pdeslaur/hl-agents/commit/a9d7c44da5396aee1eb312c67dc49fc66b05d182)), closes [#370](https://github.com/pdeslaur/hl-agents/issues/370)
* start agents with a reconciler as soon as work is queued ([#375](https://github.com/pdeslaur/hl-agents/issues/375)) ([bf1c48a](https://github.com/pdeslaur/hl-agents/commit/bf1c48ada4d3b63e96d600baf8957e4b5ab88fbe)), closes [#371](https://github.com/pdeslaur/hl-agents/issues/371)


### Code Refactoring

* move the standard package to modules/standard ([#365](https://github.com/pdeslaur/hl-agents/issues/365)) ([274369f](https://github.com/pdeslaur/hl-agents/commit/274369f71f24d46381a9ee2fcb45e4b6a508d0a3)), closes [#362](https://github.com/pdeslaur/hl-agents/issues/362)

## [0.6.0](https://github.com/pdeslaur/hl-agents/compare/v0.5.0...v0.6.0) (2026-12-23)


### ⚠ BREAKING CHANGES

* **fleet:** a fleet that has an agent with a trigger must set sources.github.observerIdentity. Before you upgrade, create an octo-sts trust policy with contents: read, issues: read and pull_requests: read for the repositories of those agents, and set observerIdentity to its name. It must differ from every agent's stsIdentity.
* **githubpaths:** HL_AGENTS_FINDINGS_FILE is gone. In the prompt of every agent with an issuesIdentity, remove the instructions to write to it, because the agent is told to use the report_findings tool. An agent with an issuesIdentity that runs agy can't pass --settings in its command.
* keepOpen is a time instead of a boolean, and closeAfter is gone. Replace `keepOpen: true` and `closeAfter: "10m"` with `keepOpen: "10m"`, and `keepOpen: false` with `keepOpen: "0s"`. There's no value that keeps sessions open forever, as `closeAfter: "off"` did. Apply the hosts first, then the agents that you apply on their own. Until then, those agents don't run, and hl-agentd logs that they have to be applied again.
* cli, model, image, command, oauth, usageLimit and transcriptPath move from the agent into the only entry of its clis list, such as clis: [{image: "...", command: ["claude"]}]. GET /agents returns them there too. Apply the host first with hl host apply, then every agent you apply on its own with hl agent apply. Those agents don't run until you apply them again.
* **fleet:** The fleet's `dispatcher` setting is gone, and releases no longer include `hl-agents-linux-amd64.tar.gz`. If you set `dispatcher`, build an `hl` that includes `hl-agentd` and `hl-agentctl` before your next apply: run `go generate ./cmd/hl` before `go build`, or follow https://pdeslaur.github.io/hl-agents/guides/add-to-your-own-hl/ for your own `hl`. Then delete the setting. If you only delete it, `hl` removes both programs from the host.
* runs no longer get HL_AGENTS_QUESTION_FILE, and a question.md is ignored. Prompts that tell the agent to write its question to that file must use the ask_question tool instead.

### Features

* add a saved queue for work that agents can't start yet ([#323](https://github.com/pdeslaur/hl-agents/issues/323)) ([6ee1822](https://github.com/pdeslaur/hl-agents/commit/6ee1822ed866e61cebf658bfc58eb312815251af)), closes [#287](https://github.com/pdeslaur/hl-agents/issues/287)
* add the githubReviews trigger and checksIdentity ([#337](https://github.com/pdeslaur/hl-agents/issues/337)) ([b322c9e](https://github.com/pdeslaur/hl-agents/commit/b322c9eafbcd9c5a746f9066219e99f1e554755d)), closes [#308](https://github.com/pdeslaur/hl-agents/issues/308)
* **agent:** add hl agent run for interactive sessions ([#181](https://github.com/pdeslaur/hl-agents/issues/181)) ([0990795](https://github.com/pdeslaur/hl-agents/commit/0990795e210d1e6580d51ebf23363405fd90efe1))
* **agent:** set the memory of an agent's microVMs ([#232](https://github.com/pdeslaur/hl-agents/issues/232)) ([03eaaaa](https://github.com/pdeslaur/hl-agents/commit/03eaaaa59f0287bc5ceb84fa2aabb568f76d307c))
* **agy:** follow the latest model with versionless names ([#222](https://github.com/pdeslaur/hl-agents/issues/222)) ([050bd7b](https://github.com/pdeslaur/hl-agents/commit/050bd7bf30175850e9f94cf79614a44817a1cc63))
* configure an agent's CLI in a list ([#249](https://github.com/pdeslaur/hl-agents/issues/249)) ([2497a23](https://github.com/pdeslaur/hl-agents/commit/2497a2357aaf7ba91145b39aa4f203c6dea278f7))
* **dispatcher:** add interactive runs that can be resumed ([#175](https://github.com/pdeslaur/hl-agents/issues/175)) ([7b798a5](https://github.com/pdeslaur/hl-agents/commit/7b798a5aba80c71b9dec548b8ec62f06dc4ab486))
* **dispatcher:** clean up interrupted runs when hl-agentd starts ([#216](https://github.com/pdeslaur/hl-agents/issues/216)) ([7c94342](https://github.com/pdeslaur/hl-agents/commit/7c94342111fd2afae059a3c25e7ed4b494b14795))
* **dispatcher:** end every run at its ttl ([#254](https://github.com/pdeslaur/hl-agents/issues/254)) ([9d0e5a0](https://github.com/pdeslaur/hl-agents/commit/9d0e5a06983caaf5f5d3aeb522ab2bf252c3abae)), closes [#229](https://github.com/pdeslaur/hl-agents/issues/229)
* **dispatcher:** pick up runs again after hl-agentd restarts ([#231](https://github.com/pdeslaur/hl-agents/issues/231)) ([55e23d7](https://github.com/pdeslaur/hl-agents/commit/55e23d707379a1d2dea5a229c4a512142abb86e1)), closes [#174](https://github.com/pdeslaur/hl-agents/issues/174)
* **fleet:** add settings for a shared GitHub poller ([#324](https://github.com/pdeslaur/hl-agents/issues/324)) ([e1ecddf](https://github.com/pdeslaur/hl-agents/commit/e1ecddf94693ebc9c8cf1a2e66e032d4d6a9f612)), closes [#288](https://github.com/pdeslaur/hl-agents/issues/288)
* **fleet:** remove the dispatcher setting ([#248](https://github.com/pdeslaur/hl-agents/issues/248)) ([24e225a](https://github.com/pdeslaur/hl-agents/commit/24e225a3fb61bf453efee8443adbf9be38e9ab67)), closes [#205](https://github.com/pdeslaur/hl-agents/issues/205)
* **fleet:** require observerIdentity in a fleet with triggers ([#350](https://github.com/pdeslaur/hl-agents/issues/350)) ([1566e3d](https://github.com/pdeslaur/hl-agents/commit/1566e3dcb642d53a8572dcfd67636aeab8aff3ef))
* **githubpaths:** let audits report their findings with an MCP tool ([#344](https://github.com/pdeslaur/hl-agents/issues/344)) ([0a3cbc6](https://github.com/pdeslaur/hl-agents/commit/0a3cbc6a20cc5b0d7d3c1bf6be58e7661e7c2514))
* **githubreviews:** let reviews report their result with an MCP tool ([#347](https://github.com/pdeslaur/hl-agents/issues/347)) ([067dc13](https://github.com/pdeslaur/hl-agents/commit/067dc138ed11ef82dea136e040357a7051179d6d)), closes [#319](https://github.com/pdeslaur/hl-agents/issues/319)
* **githubreviews:** show a skipped check on pull requests that a reviewer passes over ([#343](https://github.com/pdeslaur/hl-agents/issues/343)) ([d532b92](https://github.com/pdeslaur/hl-agents/commit/d532b92c1a7677688a8eaa63448f354dbfa49607)), closes [#310](https://github.com/pdeslaur/hl-agents/issues/310)
* **githubreviews:** start and end a review's check with its run ([#335](https://github.com/pdeslaur/hl-agents/issues/335)) ([905eb7b](https://github.com/pdeslaur/hl-agents/commit/905eb7b9d37789979c30a7a8e28eb0437030b72f))
* give each issue one Rex session with a tab per run ([#266](https://github.com/pdeslaur/hl-agents/issues/266)) ([d4ec44a](https://github.com/pdeslaur/hl-agents/commit/d4ec44aa0ea3085cfdd6bb75c3b7f179ed0c50b8)), closes [#165](https://github.com/pdeslaur/hl-agents/issues/165)
* **harness:** accept versionless Claude family model names ([#211](https://github.com/pdeslaur/hl-agents/issues/211)) ([68bd3d1](https://github.com/pdeslaur/hl-agents/commit/68bd3d13143fa5edf6b1cfd6ee6bb7cd85b1a5d6))
* **hl-agentctl:** show an issue's runs with watch ([#299](https://github.com/pdeslaur/hl-agents/issues/299)) ([5419894](https://github.com/pdeslaur/hl-agents/commit/54198949543e1f30f134443d70272d465228d20d)), closes [#271](https://github.com/pdeslaur/hl-agents/issues/271)
* **hl-agentd:** close shared sessions an hour after their work is over ([#321](https://github.com/pdeslaur/hl-agents/issues/321)) ([76e5696](https://github.com/pdeslaur/hl-agents/commit/76e5696e6c59d66e022d3c02dac139da4ae0eabf)), closes [#167](https://github.com/pdeslaur/hl-agents/issues/167)
* **hl-agentd:** open an Overview as the first tab of shared sessions ([#300](https://github.com/pdeslaur/hl-agents/issues/300)) ([37d63e6](https://github.com/pdeslaur/hl-agents/commit/37d63e64521ccec76b7c8d9300d9e3040d14e640)), closes [#272](https://github.com/pdeslaur/hl-agents/issues/272)
* read each repository once and queue its work for every agent ([#348](https://github.com/pdeslaur/hl-agents/issues/348)) ([d987781](https://github.com/pdeslaur/hl-agents/commit/d987781ca162e2cef2382853caa10f362bd0bb60))
* read unchanged GitHub lists without using rate limit ([#345](https://github.com/pdeslaur/hl-agents/issues/345)) ([03c9421](https://github.com/pdeslaur/hl-agents/commit/03c9421e2c28661cefe2a0ca583e4441ea3db11c)), closes [#327](https://github.com/pdeslaur/hl-agents/issues/327)
* **reconcile:** add githubPRs trigger for CI failures and merge conflicts ([#111](https://github.com/pdeslaur/hl-agents/issues/111)) ([5cbc554](https://github.com/pdeslaur/hl-agents/commit/5cbc554d889b9daf463876b9c920626c4f542c07))
* **reconcile:** look up one work item of a GitHub trigger by key ([#325](https://github.com/pdeslaur/hl-agents/issues/325)) ([ad93720](https://github.com/pdeslaur/hl-agents/commit/ad93720e125799fc5314f243a8613221c84c3b0e)), closes [#289](https://github.com/pdeslaur/hl-agents/issues/289)
* **reconcile:** tell a path run what changed since the last one ([#252](https://github.com/pdeslaur/hl-agents/issues/252)) ([5eb94bc](https://github.com/pdeslaur/hl-agents/commit/5eb94bcff0d341513c3a5439c2cfc1369ab5e612)), closes [#225](https://github.com/pdeslaur/hl-agents/issues/225)
* **reconcile:** wake githubPRs agents on trusted PR comments after last push ([#115](https://github.com/pdeslaur/hl-agents/issues/115)) ([bdfd28d](https://github.com/pdeslaur/hl-agents/commit/bdfd28d52999c7655d99629784c612a3229a289c))
* **reconcile:** wake githubPRs agents on trusted unresolved review threads ([#114](https://github.com/pdeslaur/hl-agents/issues/114)) ([7aeb9f1](https://github.com/pdeslaur/hl-agents/commit/7aeb9f1fd1b50dd7f87ff5aa08c457c4c6a591af))
* remove the question.md file ([#246](https://github.com/pdeslaur/hl-agents/issues/246)) ([a50ba5e](https://github.com/pdeslaur/hl-agents/commit/a50ba5e52db24578ea0a578e4bf159b6ac014944)), closes [#201](https://github.com/pdeslaur/hl-agents/issues/201)
* **review:** publish agent review findings as a GitHub check ([#176](https://github.com/pdeslaur/hl-agents/issues/176)) ([8a36e16](https://github.com/pdeslaur/hl-agents/commit/8a36e16405b3fa9da0fa8822f788da52f9688800))
* run agents on queued work within their limits and schedule ([#349](https://github.com/pdeslaur/hl-agents/issues/349)) ([989ea51](https://github.com/pdeslaur/hl-agents/commit/989ea516e117afa220e2caf898eee223b262d7fa)), closes [#329](https://github.com/pdeslaur/hl-agents/issues/329)
* run an agent on the next CLI when a plan is at its limit ([#258](https://github.com/pdeslaur/hl-agents/issues/258)) ([045d6ea](https://github.com/pdeslaur/hl-agents/commit/045d6ea30e67467e128dcb42cd2d10f15cf8a630)), closes [#213](https://github.com/pdeslaur/hl-agents/issues/213)
* start agents with a trigger from the shared queue ([#357](https://github.com/pdeslaur/hl-agents/issues/357)) ([eb1d728](https://github.com/pdeslaur/hl-agents/commit/eb1d728589bf078deeaf3fc2a8903443bf2a7b93)), closes [#331](https://github.com/pdeslaur/hl-agents/issues/331)
* **triggers:** find pull request commits that need a review ([#234](https://github.com/pdeslaur/hl-agents/issues/234)) ([a155a32](https://github.com/pdeslaur/hl-agents/commit/a155a32a6496b8e00b0e4e745521f36ec28b320b))
* turn keepOpen into a time and remove closeAfter ([#264](https://github.com/pdeslaur/hl-agents/issues/264)) ([bc7009a](https://github.com/pdeslaur/hl-agents/commit/bc7009aa4469af557b13226b10fb96625aa1162e)), closes [#230](https://github.com/pdeslaur/hl-agents/issues/230)
* **worktree:** support checking out existing remote branches ([#109](https://github.com/pdeslaur/hl-agents/issues/109)) ([0d58a90](https://github.com/pdeslaur/hl-agents/commit/0d58a90adf4de1f70a8f8d77440c47b1f4b2a49a))


### Bug Fixes

* **agent:** say what to do when Rex's Remote Control is off ([#241](https://github.com/pdeslaur/hl-agents/issues/241)) ([b3202c9](https://github.com/pdeslaur/hl-agents/commit/b3202c9460565649f70831ac1189e9a4bc2e3d02)), closes [#186](https://github.com/pdeslaur/hl-agents/issues/186)
* **dispatcher:** keep in-flight scheduled runs alive on schedule reload ([#199](https://github.com/pdeslaur/hl-agents/issues/199)) ([2917b72](https://github.com/pdeslaur/hl-agents/commit/2917b72c46b76b65d3cb2247225c3f276ee1ca70))
* **findings:** apply configured labels only when creating issues ([#210](https://github.com/pdeslaur/hl-agents/issues/210)) ([e02469b](https://github.com/pdeslaur/hl-agents/commit/e02469b4bac132fda63de47247461c639416f264))
* **fleet:** keep the other agents running when one can't be read ([#253](https://github.com/pdeslaur/hl-agents/issues/253)) ([de0f3af](https://github.com/pdeslaur/hl-agents/commit/de0f3af42a052b55d1ddceaef508142c4494abc0)), closes [#228](https://github.com/pdeslaur/hl-agents/issues/228)
* **githubreviews:** publish a review later when GitHub was down ([#342](https://github.com/pdeslaur/hl-agents/issues/342)) ([d5399ca](https://github.com/pdeslaur/hl-agents/commit/d5399ca964dff27a19686d749110b1aaa0ab7f5c)), closes [#309](https://github.com/pdeslaur/hl-agents/issues/309)
* **hl-agentd:** refuse a run when a setting is outside the schema's limits ([#320](https://github.com/pdeslaur/hl-agents/issues/320)) ([90fd564](https://github.com/pdeslaur/hl-agents/commit/90fd564989fd93b3902adf89393b7217ea25d961)), closes [#133](https://github.com/pdeslaur/hl-agents/issues/133)
* **hl-agentd:** refuse a run when any of its agent's settings is invalid ([#306](https://github.com/pdeslaur/hl-agents/issues/306)) ([fdb27b9](https://github.com/pdeslaur/hl-agents/commit/fdb27b9b16c4667f95acd6db64322b55d834e979)), closes [#277](https://github.com/pdeslaur/hl-agents/issues/277)
* **proxy:** check allowHosts on every HTTP request ([#283](https://github.com/pdeslaur/hl-agents/issues/283)) ([e334463](https://github.com/pdeslaur/hl-agents/commit/e33446395602f64350a52a78a88ad18e771df024))
* **reconcile:** paginate githubIssues issue and open PR listing ([#156](https://github.com/pdeslaur/hl-agents/issues/156)) ([40b0be8](https://github.com/pdeslaur/hl-agents/commit/40b0be89ed98d5528e7804275a742678c87bb613))
* **reconcile:** wait for running CI checks when includeCI is false ([#206](https://github.com/pdeslaur/hl-agents/issues/206)) ([2de43cd](https://github.com/pdeslaur/hl-agents/commit/2de43cda8ebaf6fe882b500e44ac21f623b0d192))
* **runner:** remove a run's microVM when its session ends ([#183](https://github.com/pdeslaur/hl-agents/issues/183)) ([c01042e](https://github.com/pdeslaur/hl-agents/commit/c01042e48bf5f97d1f446f1312a0d99897cef335))
* **triggers:** read every page of what a pull request has ([#233](https://github.com/pdeslaur/hl-agents/issues/233)) ([c6a52f8](https://github.com/pdeslaur/hl-agents/commit/c6a52f899ad97356b738e4f19dde0c15fef873e6)), closes [#178](https://github.com/pdeslaur/hl-agents/issues/178)
* **untrusted:** escape all untrusted-content tag spellings in Wrap ([#200](https://github.com/pdeslaur/hl-agents/issues/200)) ([4a5aff7](https://github.com/pdeslaur/hl-agents/commit/4a5aff7898560f9842570be814374cdd74948a21))

## [0.5.0](https://github.com/pdeslaur/hl-agents/compare/v0.4.1...v0.5.0) (2026-12-21)


### Features

* **agy:** give agy runs the ask_question tool when questionIdentity is set ([#92](https://github.com/pdeslaur/hl-agents/issues/92)) ([43e2a55](https://github.com/pdeslaur/hl-agents/commit/43e2a5509731890541e6c5439b17d1f8e77d64a3))
* **agy:** match Google AI quota groups accurately and document Claude models ([#89](https://github.com/pdeslaur/hl-agents/issues/89)) ([aa5e842](https://github.com/pdeslaur/hl-agents/commit/aa5e842d5d48fa0747af64e84faa3e881c3b0410))
* **dispatcher:** let agent CLIs mount read-only guest files ([#91](https://github.com/pdeslaur/hl-agents/issues/91)) ([ce41ebf](https://github.com/pdeslaur/hl-agents/commit/ce41ebf745d58f2121a6a53c3ef2f5154a827bb9))
* **dispatcher:** wire audit runs with issuesIdentity and findings reconciliation ([#105](https://github.com/pdeslaur/hl-agents/issues/105)) ([720999a](https://github.com/pdeslaur/hl-agents/commit/720999ab56b8bee54db0a065d002f5b266ddd966))
* **findings:** add findings schema and safe findings.json reader ([#102](https://github.com/pdeslaur/hl-agents/issues/102)) ([a97412a](https://github.com/pdeslaur/hl-agents/commit/a97412a3706bd6ccf1aa78d2611ae2bd3fca0c95))
* **findings:** add host-side issue reconciler for audit findings ([#103](https://github.com/pdeslaur/hl-agents/issues/103)) ([84ef9b7](https://github.com/pdeslaur/hl-agents/commit/84ef9b7a3be8813fad512a142bde6762f46fb411))
* **reconcile:** add githubPaths trigger with tree-SHA skipping ([#104](https://github.com/pdeslaur/hl-agents/issues/104)) ([a16332d](https://github.com/pdeslaur/hl-agents/commit/a16332d385a2efe6dfe27ad5cd22d0c792a3c8f5))


### Bug Fixes

* **agy:** default runs to --dangerously-skip-permissions ([#93](https://github.com/pdeslaur/hl-agents/issues/93)) ([a7092c7](https://github.com/pdeslaur/hl-agents/commit/a7092c70c6d91a72e68a24aa2a016ad15fe41bcc))
* **agy:** update question tests for --dangerously-skip-permissions default ([#96](https://github.com/pdeslaur/hl-agents/issues/96)) ([b507e06](https://github.com/pdeslaur/hl-agents/commit/b507e06d75906099b102c6d74c59dacca08d90f3))
* **runner:** kill Rex session after non-KeepOpen run finishes ([#97](https://github.com/pdeslaur/hl-agents/issues/97)) ([3dab170](https://github.com/pdeslaur/hl-agents/commit/3dab1708cd5261660c5eaf3de6de4faf81aa39f5))

## [0.4.1](https://github.com/pdeslaur/hl-agents/compare/v0.4.0...v0.4.1) (2026-12-21)


### Bug Fixes

* **dispatcher:** clear entrypoint for Google usage check ([#85](https://github.com/pdeslaur/hl-agents/issues/85)) ([1314f37](https://github.com/pdeslaur/hl-agents/commit/1314f377a92eebeaeca01ec14d30e1baafaa1474))

## [0.4.0](https://github.com/pdeslaur/hl-agents/compare/v0.3.0...v0.4.0) (2026-12-21)


### Features

* **dispatcher:** close an agent's session when it finishes ([#61](https://github.com/pdeslaur/hl-agents/issues/61)) ([29140c1](https://github.com/pdeslaur/hl-agents/commit/29140c112b01615947dbff0db070989463206e69))
* **dispatcher:** end the session once the agent asks its question ([#70](https://github.com/pdeslaur/hl-agents/issues/70)) ([3c701ba](https://github.com/pdeslaur/hl-agents/commit/3c701baef7cfb2427ef8f63f35ad404a16ab6224))
* **dispatcher:** let agents use more of a usage window as it nears its reset ([#54](https://github.com/pdeslaur/hl-agents/issues/54)) ([9835288](https://github.com/pdeslaur/hl-agents/commit/9835288f35dba496f0bb991653c95590063d4367))
* **dispatcher:** serve an ask_question MCP tool inside the guest ([#69](https://github.com/pdeslaur/hl-agents/issues/69)) ([b1322ca](https://github.com/pdeslaur/hl-agents/commit/b1322ca8d1186c86e1b6bfdb62cab238947ab921))
* **dispatcher:** stop agy agents at the Google plan's usage limit ([#76](https://github.com/pdeslaur/hl-agents/issues/76)) ([db37115](https://github.com/pdeslaur/hl-agents/commit/db37115263bfbb6945996494fcae3a8f13c0ec1b))
* **fleet:** choose the model for each agent ([#57](https://github.com/pdeslaur/hl-agents/issues/57)) ([1fb2517](https://github.com/pdeslaur/hl-agents/commit/1fb2517dbc59888797c0faa1fe9154c038531f04))
* **fleet:** give agents skills from the config ([#64](https://github.com/pdeslaur/hl-agents/issues/64)) ([7d2ba03](https://github.com/pdeslaur/hl-agents/commit/7d2ba0385888764f517e99a4ff4be5b7e2cdc157)), closes [#47](https://github.com/pdeslaur/hl-agents/issues/47)
* **harness:** run agents with agy ([#74](https://github.com/pdeslaur/hl-agents/issues/74)) ([da88ceb](https://github.com/pdeslaur/hl-agents/commit/da88cebec8f8fa52d3f01e279e8165967ad25325))
* **question:** post questions with numbered options and map /answer N to an option ([#68](https://github.com/pdeslaur/hl-agents/issues/68)) ([8ce723d](https://github.com/pdeslaur/hl-agents/commit/8ce723d64f5b2eaf22ff0d354be9269a3f73d9a7))
* **reconcile:** add includeBlocked option to githubIssues trigger ([#62](https://github.com/pdeslaur/hl-agents/issues/62)) ([de3abd9](https://github.com/pdeslaur/hl-agents/commit/de3abd98809227ce96e7370424ccfd62aafe9431))
* **reconcile:** skip issues with open blockers or sub-issues ([#56](https://github.com/pdeslaur/hl-agents/issues/56)) ([3468477](https://github.com/pdeslaur/hl-agents/commit/3468477e8539555f154f1711cb19cfddae22b2a0))
* **usage:** parse the Google plan's agy usage report ([#75](https://github.com/pdeslaur/hl-agents/issues/75)) ([8f7b725](https://github.com/pdeslaur/hl-agents/commit/8f7b725c77148d8d9ecdb822b35dec8d25b74813))


### Bug Fixes

* **dispatcher:** don't count a run as an attempt if the agent never started ([#63](https://github.com/pdeslaur/hl-agents/issues/63)) ([36ae323](https://github.com/pdeslaur/hl-agents/commit/36ae323397904c317fd6e1e29e418c4d2aa456c5)), closes [#43](https://github.com/pdeslaur/hl-agents/issues/43)
* **reconcile:** don't re-dispatch an issue whose agent PR already merged ([#67](https://github.com/pdeslaur/hl-agents/issues/67)) ([96349be](https://github.com/pdeslaur/hl-agents/commit/96349be33f4e64dea3a05bffc976a10760484afc)), closes [#51](https://github.com/pdeslaur/hl-agents/issues/51)
* **runner:** don't let attached clients keep finished sessions open ([#66](https://github.com/pdeslaur/hl-agents/issues/66)) ([ba56ee2](https://github.com/pdeslaur/hl-agents/commit/ba56ee293d13881fb96dd986cb0279545ee36055))
* **worktree:** give each agent its own worktree and replace leftovers ([#65](https://github.com/pdeslaur/hl-agents/issues/65)) ([295816b](https://github.com/pdeslaur/hl-agents/commit/295816b53c4eb87e1bb9940560c789074ef1da40))

## [0.3.0](https://github.com/pdeslaur/hl-agents/compare/v0.2.0...v0.3.0) (2026-12-20)


### Features

* add agents.agent workload module and live config reload ([#24](https://github.com/pdeslaur/hl-agents/issues/24)) ([6f55db0](https://github.com/pdeslaur/hl-agents/commit/6f55db0db03d295fd029c4cab02db73cd5ed5888))
* **dispatcher:** let agents ask a question on the issue and wait for an answer ([#52](https://github.com/pdeslaur/hl-agents/issues/52)) ([10fc61e](https://github.com/pdeslaur/hl-agents/commit/10fc61e91c3feaf217d8d6c40646a7c088d015dc))
* limit runs by subscription usage and attempts per issue ([#32](https://github.com/pdeslaur/hl-agents/issues/32)) ([9cbacd7](https://github.com/pdeslaur/hl-agents/commit/9cbacd7ee17d4b58dc9f7a6aca62fde0bdca91b5))
* **reconcile:** support optional label, excludeLabels, and authors in githubIssues trigger ([#30](https://github.com/pdeslaur/hl-agents/issues/30)) ([544c9dd](https://github.com/pdeslaur/hl-agents/commit/544c9dd1aee6eac6573c9e61dc069f8b0e9350c6))
* **runner:** keep session transcripts after a run ends ([#50](https://github.com/pdeslaur/hl-agents/issues/50)) ([fe936e1](https://github.com/pdeslaur/hl-agents/commit/fe936e1de5a70fa9d4c9265b696c7d85e8801313))


### Bug Fixes

* append rendered prompt directly to command instead of hardcoding -p ([#22](https://github.com/pdeslaur/hl-agents/issues/22)) ([4e64e74](https://github.com/pdeslaur/hl-agents/commit/4e64e74bf29be14f0312fc18b7139325bde12c2f))
* **docs:** render icon.png with transparent background ([#45](https://github.com/pdeslaur/hl-agents/issues/45)) ([1b149f0](https://github.com/pdeslaur/hl-agents/commit/1b149f01bbcd38eb914d7bd3ea6ae30ad4eff3f0))
* **proxy:** load config/agents/*.json and hot-reload allowHosts ([#49](https://github.com/pdeslaur/hl-agents/issues/49)) ([c37bb30](https://github.com/pdeslaur/hl-agents/commit/c37bb300673af2df31f1e6b4abb13cfa1ddf96da)), closes [#27](https://github.com/pdeslaur/hl-agents/issues/27)
* **reconcile:** return error when all repos fail to mint token or poll GitHub ([#36](https://github.com/pdeslaur/hl-agents/issues/36)) ([9419359](https://github.com/pdeslaur/hl-agents/commit/94193595859582a0772b0b07acea88f80b885fce))
* **runner:** pass ExtraEnv via 0600 --env-file instead of podman argv ([#33](https://github.com/pdeslaur/hl-agents/issues/33)) ([a32fcca](https://github.com/pdeslaur/hl-agents/commit/a32fcca3f1517931d8f66ad85c1e100a4eabb46f))
* **scheduler:** wait a full interval after a scheduled run finishes ([#41](https://github.com/pdeslaur/hl-agents/issues/41)) ([80157fe](https://github.com/pdeslaur/hl-agents/commit/80157fe497040c20e3a7844b31573f92fbb9c158)), closes [#29](https://github.com/pdeslaur/hl-agents/issues/29)
* set IS_SANDBOX=1 in microVM container environment ([#19](https://github.com/pdeslaur/hl-agents/issues/19)) ([4ba5271](https://github.com/pdeslaur/hl-agents/commit/4ba5271d0c6ef6b468539045cda4af39ab52c23c))

## [0.2.0](https://github.com/pdeslaur/hl-agents/compare/v0.1.1...v0.2.0) (2026-12-20)


### ⚠ BREAKING CHANGES

* replace flat issueLabel with typed trigger union and reconcile.Source ([#13](https://github.com/pdeslaur/hl-agents/issues/13))

### Features

* add GitHub issue reconciler and on-demand reconcile command ([#11](https://github.com/pdeslaur/hl-agents/issues/11)) ([1d21b50](https://github.com/pdeslaur/hl-agents/commit/1d21b5084c635e329d8458b0093aed8cc98a1157))
* embed hl-agentd and hl-agentctl binaries via hl.AgentBins() ([#8](https://github.com/pdeslaur/hl-agents/issues/8)) ([b0aa839](https://github.com/pdeslaur/hl-agents/commit/b0aa83942be4708ef521a118872208cce86c43d5))
* mint per-run GitHub tokens via SPIRE and octo-sts ([#10](https://github.com/pdeslaur/hl-agents/issues/10)) ([d7b1d8f](https://github.com/pdeslaur/hl-agents/commit/d7b1d8f8ead358724f9cbd832adc75c62aa8eca5))
* replace flat issueLabel with typed trigger union and reconcile.Source ([#13](https://github.com/pdeslaur/hl-agents/issues/13)) ([25969a6](https://github.com/pdeslaur/hl-agents/commit/25969a6ec79b7296be3564ce32c37745dcf5b8d6))

## [0.1.1](https://github.com/pdeslaur/hl-agents/compare/v0.1.0...v0.1.1) (2026-12-20)


### Bug Fixes

* self-contained git clones, lowercase proxy env, and rex tailscale ([37083e6](https://github.com/pdeslaur/hl-agents/commit/37083e65cf3ee6786fb09bebc4600dd3957122f2))
