# Changelog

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
