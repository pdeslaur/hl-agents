# Changelog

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
