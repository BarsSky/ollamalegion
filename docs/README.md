# OllamaLegion - documentation

> **English** (current) | [Русский](README.ru.md)
>
> The project book: table of contents, reading paths by role and links to every
> section. One document - one file in its topic directory. `<name>.md` is the
> English version, `<name>.ru.md` the Russian one. A dash `-` in the English
> column means the translation is not ready yet.

## How to read

- **Stand operator:** start with [quick start](#quick-start), then
  [operations](#operations) and [troubleshooting](operations/troubleshooting.md).
- **Incident engineer:** [history and repetitions](operations/history-and-repetition.md),
  [answers twice](operations/repeated-answers-r758.md),
  [A10 acceptance](operations/a10-acceptance-r864.md).
- **Developer:** [architecture](#architecture), [operator rules](architecture/operator-rules.md),
  [style and lints](development/style-compliance.md).
- **Release engineer:** [release v0.7.623](releases/v0.7.623-release-notes.md),
  [compose guide](operations/docker-compose-guide.md), [debts](architecture/debts.md).

## Contents

- [Quick start](#quick-start)
- [Architecture](#architecture)
- [Operations](#operations)
- [WebUI](#webui)
- [API and references](#api-and-references)
- [Features](#features)
- [Development](#development)
- [Releases](#releases)
- [Plans and debts](#plans-and-debts)

## Quick start

| Document | Russian | English | What it covers |
|---|---|---|---|
| **Installation and build** | [RU](getting-started/installation.ru.md) | [EN](getting-started/installation.md) | Requirements, docker build, local build, stub. |
| **Deployment** | [RU](getting-started/deployment.ru.md) | [EN](getting-started/deployment.md) | Profiles, workers, environments, ports. |
| **Configuration** | [RU](getting-started/configuration.ru.md) | [EN](getting-started/configuration.md) | Balancer config.json, env, nginx, WebUI. |
| **Hardware presets** | [RU](getting-started/hardware-presets.ru.md) | [EN](getting-started/hardware-presets.md) | .env presets for RTX 30xx/40xx/50xx and A10. |

## Architecture

| Document | Russian | English | What it covers |
|---|---|---|---|
| **Request lifecycle** | [RU](architecture/request-lifecycle.ru.md) | [EN](architecture/request-lifecycle.md) | Window, finish reasons, usage, refusal registry. |
| **Request lifecycle guide (with diagrams)** | [RU](architecture/request-lifecycle-guide.ru.md) | [EN](architecture/request-lifecycle-guide.md) | Human-readable step-by-step request scheme. |
| **Balancing and sessions** | [RU](architecture/balancing-guide.ru.md) | [EN](architecture/balancing-guide.md) | Scoring, backend choice, session binding. |
| **Backend potential** | [RU](architecture/backend-potential.ru.md) | [EN](architecture/backend-potential.md) | S/A/B/C/D hardware level, v2 formula, limits, calibration plan. |
| **RPC coordinator** | [RU](architecture/rpc-coordinator.ru.md) | [EN](architecture/rpc-coordinator.md) | Roles, state, RPC output limits. |
| **RPC layout rules** | [RU](architecture/rpc-layout-rules.ru.md) | [EN](architecture/rpc-layout-rules.md) | One commit, architecture, explicit master-donor bindings. |
| **Layer sharding** | [RU](architecture/layer-sharding.ru.md) | [EN](architecture/layer-sharding.md) | Layers across backends, containers, parameters. |
| **Split GGUF** | [RU](architecture/split-gguf.ru.md) | [EN](architecture/split-gguf.md) | Model parts, first part, deleting the set. |
| **llama.cpp version** | [RU](architecture/llama-cpp-pin.ru.md) | [EN](architecture/llama-cpp-pin.md) | Pin v1.1.1, upstream check (RPC 12) and the update checklist. |
| **Operator rules** | [RU](architecture/operator-rules.ru.md) | [EN](architecture/operator-rules.md) | OR-1...OR-12 registry with steward tests. |
| **Balancer behaviour map** | [RU](architecture/balancer-behavior-map.ru.md) | [EN](architecture/balancer-behavior-map.md) | Entry, guards, choice, history, RPC. |
| **Model parameters and ownership** | [RU](architecture/model-policy.ru.md) | [EN](architecture/model-policy.md) | Auto-load sources, per-slot window, chat owner, reasoning, capacity, diagnostics. |
| **Model sampling recommendations** | [RU](architecture/model-sampling-recommendations.ru.md) | [EN](architecture/model-sampling-recommendations.md) | R1092: per-model sampling defaults, precedence, R249 fallback, reload policy. |
| **Prefix cache** | [RU](architecture/prefix-cache.ru.md) | [EN](architecture/prefix-cache.md) | KV reuse and hybrid memory. |
| **Context window numbers** | [RU](architecture/context-numbers.ru.md) | [EN](architecture/context-numbers.md) | Slot, total window, ceilings, growth. |
| **Feature switches** | [RU](architecture/feature-switches.ru.md) | [EN](architecture/feature-switches.md) | Flag registry, including R862-R864. |
| **Project debts** | [RU](architecture/debts.ru.md) | [EN](architecture/debts.md) | Deliberately undone, with file:line. |
| **Agent loop** | [RU](architecture/agent-loop-diagnostics.ru.md) | [EN](architecture/agent-loop-diagnostics.md) | Diagnosing repeating symptoms. |
| **Agent Tool Contract** | [RU](architecture/agent-protocol-contract.ru.md) | [EN](architecture/agent-protocol-contract.md) | Canonical tools/context contract, adapters, no agent-specific patches. |
| **Loop safety contract** | [RU](architecture/loop-safety-contract.ru.md) | [EN](architecture/loop-safety-contract.md) | Terms, layer order, and invariants for R776/R887/R890/R891/R898. |
| **Model-facing prompt channel** | [RU](architecture/prompt-instruction-channel.ru.md) | [EN](architecture/prompt-instruction-channel.md) | System policy, no service text in user/tool, inventory R445/R455/R832/R887/R891/R1049. |
| **JSON Schema validation contract** | [RU](architecture/schema-validation-contract.ru.md) | [EN](architecture/schema-validation-contract.md) | All tools, supported schema subset, explicit error without an invalid tool call. |
| **Agent rules (AGENTS.md)** | [RU](../AGENTS.md) | - | Mandatory rules for all sessions and agents. |

## Operations

| Document | Russian | English | What it covers |
|---|---|---|---|
| **Compose stack** | [RU](operations/deployment-stack.ru.md) | [EN](operations/deployment-stack.md) | Profiles, tokens, registry, diagnostics. |
| **Up from scratch** | [RU](operations/up-from-scratch.ru.md) | [EN](operations/up-from-scratch.md) | Clean machine, identity, start order. |
| **Compose guide** | [RU](operations/docker-compose-guide.ru.md) | [EN](operations/docker-compose-guide.md) | Canonical file and historical examples. |
| **Clean host build** | [RU](operations/clean-host-build.ru.md) | [EN](operations/clean-host-build.md) | Identity, all images, checks. |
| **Troubleshooting** | [RU](operations/troubleshooting.ru.md) | [EN](operations/troubleshooting.md) | Symptoms, causes, fixes. |
| **Disk is full** | [RU](operations/docker-disk-full.ru.md) | - | Downloads, vhdx, docker cleanup. |
| **Model tuning** | [RU](operations/model-tuning-reference.ru.md) | [EN](operations/model-tuning-reference.md) | Window, KV, layers, reasoning budget. |
| **Context optimizer** | [RU](operations/context-optimizer.ru.md) | [EN](operations/context-optimizer.md) | Off switch, budgets, WebUI, audit, setup help. |
| **History and repetitions** | [RU](operations/history-and-repetition.ru.md) | [EN](operations/history-and-repetition.md) | Prompt assembly, R838, reasoning, R864. |
| **Answers twice (R758)** | [RU](operations/repeated-answers-r758.ru.md) | [EN](operations/repeated-answers-r758.md) | Why the client repeats a turn. |
| **A10 acceptance (R864)** | [RU](operations/a10-acceptance-r864.ru.md) | [EN](operations/a10-acceptance-r864.md) | Run and bundle checks. |
| **Reload wait (R771)** | [RU](operations/nctx-reload-wait-serve-r771.ru.md) | - | 503, waiting, skipped reload. |
| **Image-bundle transfer** | [RU](operations/image-bundle-transfer-r759.ru.md) | - | Moving bundles between nodes. |
| **Model share (R868)** | [RU](operations/model-share.ru.md) | [EN](operations/model-share.md) | Single/split GGUF and bundles between nodes. |
| **GGUF re-export** | [RU](operations/gguf-reexport.ru.md) | [EN](operations/gguf-reexport.md) | Repacking and metadata. |
| **Trainer** | [RU](operations/trainer.ru.md) | [EN](operations/trainer.md) | SFT/DPO, data, checkpoints. |
| **Donor update** | [RU](operations/donor-update.ru.md) | [EN](operations/donor-update.md) | Updating and rolling back a node image. |
| **Layout node VRAM** | [RU](operations/rpc-donor-vram-lifecycle.ru.md) | [EN](operations/rpc-donor-vram-lifecycle.md) | When VRAM is released. |
| **GPU temperature (R757)** | [RU](operations/gpu-temperature-r757.ru.md) | - | Threshold and throttling. |

## WebUI

| Document | Russian | English | What it covers |
|---|---|---|---|
| **Backends page** | [RU](webui/backends/README.ru.md) | - | Node and binding cards, confirmation. |
| **Roles and bindings** | - | [EN](webui/backends/roles.md) | Role versus explicit binding. |
| **"Do not use"** | - | [EN](webui/backends/use-off.md) | Excluding a node with a toggle. |
| **Image rescan** | - | [EN](webui/image/disk-rescan.md) | Refreshing the on-disk inventory. |

## API and references

| Document | Russian | English | What it covers |
|---|---|---|---|
| **HTTP API** | [RU](api/api.ru.md) | [EN](api/api.md) | Endpoints, including master-donor bindings. |
| **Environment variables** | [RU](api/env-vars.ru.md) | [EN](api/env-vars.md) | Full list and defaults. |
| **Metrics** | [RU](api/metrics.ru.md) | [EN](api/metrics.md) | Names, units, sources. |
| **Worker metrics** | [RU](api/cppworker-metrics-collection.ru.md) | [EN](api/cppworker-metrics-collection.md) | How the worker collects and serves metrics. |

## Features

| Document | Russian | English | What it covers |
|---|---|---|---|
| **Image generation** | [RU](features/image-generation.ru.md) | [EN](features/image-generation.md) | imageworker, bundle, profiles. |
| **Worker model parameters** | [RU](features/cppworker-model-params.ru.md) | [EN](features/cppworker-model-params.md) | How parameters reach llama.cpp. |
| **WebUI authentication** | [RU](features/webui-auth.ru.md) | [EN](features/webui-auth.md) | Login, roles, sessions. |
| **Cline agent loop** | [RU](features/cline-agent-loop.ru.md) | [EN](features/cline-agent-loop.md) | Tools, thinking, history. |

## Development

| Document | Russian | English | What it covers |
|---|---|---|---|
| **Style and lints** | [RU](development/style-compliance.ru.md) | [EN](development/style-compliance.md) | Code, docs, i18n rules. |
| **Log localization** | [RU](development/i18n-logs.ru.md) | [EN](development/i18n-logs.md) | i18n.T and the untranslated budget. |
| **CI self-hosted runner** | [RU](development/ci-self-hosted-runner.ru.md) | [EN](development/ci-self-hosted-runner.md) | Runner setup. |

## Releases

| Document | Russian | English | What it covers |
|---|---|---|---|
| **v0.7.623 (R868)** | [RU](releases/v0.7.623-release-notes.ru.md) | [EN](releases/v0.7.623-release-notes.md) | Multi-part split GGUF transfer in "Share model". |
| **v0.7.622 (R865–R867)** | [RU](releases/v0.7.622-release-notes.ru.md) | [EN](releases/v0.7.622-release-notes.md) | Structured chat parsing, UTF-8 alignment, bundle acceptance. |
| **v0.7.621 (R864/R865)** | [RU](releases/v0.7.621-release-notes.ru.md) | [EN](releases/v0.7.621-release-notes.md) | History without "fetch again", reasoning, 503, baseline. |
| **v0.7.247 (R487/R488)** | [RU](releases/v0.7.247-release-notes.ru.md) | [EN](releases/v0.7.247-release-notes.md) | Addressable cancel and diagnostics rings. |
| **v1.0** | [RU](releases/v1.0-release-notes.ru.md) | [EN](releases/v1.0-release-notes.md) | First stable contour and smoke checklist. |

## Plans and debts

| Document | Russian | English | What it covers |
|---|---|---|---|
| **WebUI debts** | [RU](plans/2026-12-08-webui-debts.ru.md) | - | 24 items, including exact load parameters. |
| **Repository cleanup** | [RU](plans/archive/2026-12-08-repo-cleanup.ru.md) | - | Cleanup phases before release. |
| **llama.cpp bridge plan** | [RU](plans/2026-12-07-full-llama-control-and-rpc-cache.ru.md) | - | R1-R6: control, cache, layout. |
| **Project debts** | [RU](architecture/debts.ru.md) | - | Prioritized registry. |
## Full catalog

| Document | Russian | English |
|---|---|---|
| `api/webui-login-offline.md` | - | [EN](api/webui-login-offline.md) |
| `architecture/availability-first-r493.md` | [RU](architecture/availability-first-r493.ru.md) | [EN](architecture/availability-first-r493.md) |
| `architecture/backend-type-isolation.md` | [RU](architecture/backend-type-isolation.ru.md) | [EN](architecture/backend-type-isolation.md) |
| `architecture/backend-type-isolation.ru.md` | [RU](architecture/backend-type-isolation.ru.md) | [EN](architecture/backend-type-isolation.md) |
| `architecture/balancer-behavior-map.md` | [RU](architecture/balancer-behavior-map.ru.md) | [EN](architecture/balancer-behavior-map.md) |
| `architecture/balancer-behavior-map.ru.md` | [RU](architecture/balancer-behavior-map.ru.md) | [EN](architecture/balancer-behavior-map.md) |
| `architecture/balancer-cppworker-contract.md` | [RU](architecture/balancer-cppworker-contract.ru.md) | [EN](architecture/balancer-cppworker-contract.md) |
| `architecture/balancer-cppworker-contract.ru.md` | [RU](architecture/balancer-cppworker-contract.ru.md) | [EN](architecture/balancer-cppworker-contract.md) |
| `architecture/bridge-api.md` | [RU](architecture/bridge-api.ru.md) | [EN](architecture/bridge-api.md) |
| `architecture/bridge-api.ru.md` | [RU](architecture/bridge-api.ru.md) | [EN](architecture/bridge-api.md) |
| `architecture/model-families.md` | - | [EN](architecture/model-families.md) |
| `architecture/r459-window-policy-options.md` | [RU](architecture/r459-window-policy-options.ru.md) | [EN](architecture/r459-window-policy-options.md) |
| `architecture/r459-window-policy-options.ru.md` | [RU](architecture/r459-window-policy-options.ru.md) | [EN](architecture/r459-window-policy-options.md) |
| `architecture/refactoring-plan.md` | [RU](architecture/refactoring-plan.ru.md) | [EN](architecture/refactoring-plan.md) |
| `architecture/request-plan-r493.md` | - | [EN](architecture/request-plan-r493.md) |
| `architecture/rpc-link-bandwidth.md` | [RU](architecture/rpc-link-bandwidth.ru.md) | [EN](architecture/rpc-link-bandwidth.md) |
| `architecture/rpc-link-bandwidth.ru.md` | [RU](architecture/rpc-link-bandwidth.ru.md) | [EN](architecture/rpc-link-bandwidth.md) |
| `architecture/stats-and-context-check.md` | [RU](architecture/stats-and-context-check.ru.md) | [EN](architecture/stats-and-context-check.md) |
| `architecture/virtual-router.md` | [RU](architecture/virtual-router.ru.md) | [EN](architecture/virtual-router.md) |
| `architecture/virtual-router.ru.md` | [RU](architecture/virtual-router.ru.md) | [EN](architecture/virtual-router.md) |
| `architecture/window-align-r494.md` | [RU](architecture/window-align-r494.ru.md) | [EN](architecture/window-align-r494.md) |
| `architecture/window-align-r494.ru.md` | [RU](architecture/window-align-r494.ru.md) | [EN](architecture/window-align-r494.md) |
| `features/image-components.md` | [RU](features/image-components.ru.md) | [EN](features/image-components.md) |
| `features/inkling2-loop.md` | [RU](features/inkling2-loop.ru.md) | [EN](features/inkling2-loop.md) |
| `features/inkling2-loop.ru.md` | [RU](features/inkling2-loop.ru.md) | [EN](features/inkling2-loop.md) |
| `features/media-engines.md` | [RU](features/media-engines.ru.md) | [EN](features/media-engines.md) |
| `features/unimate.ru.md` | [RU](features/unimate.ru.md) | - |
| `features/media-generation.md` | [RU](features/media-generation.ru.md) | [EN](features/media-generation.md) |
| `features/rpc-benchmark-qwen38.md` | [RU](features/rpc-benchmark-qwen38.ru.md) | [EN](features/rpc-benchmark-qwen38.md) |
| `features/rpc-benchmark-qwen38.ru.md` | [RU](features/rpc-benchmark-qwen38.ru.md) | [EN](features/rpc-benchmark-qwen38.md) |
| `features/trainer-engines.md` | [RU](features/trainer-engines.ru.md) | [EN](features/trainer-engines.md) |
| `features/webui-demo.md` | [RU](features/webui-demo.ru.md) | [EN](features/webui-demo.md) |
| `features/webui-demo.ru.md` | [RU](features/webui-demo.ru.md) | [EN](features/webui-demo.md) |
| `operations/agent-deployment.md` | [RU](operations/agent-deployment.ru.md) | [EN](operations/agent-deployment.md) |
| `operations/agent-deployment.ru.md` | [RU](operations/agent-deployment.ru.md) | [EN](operations/agent-deployment.md) |
| `operations/deployment-remote-balancer.md` | [RU](operations/deployment-remote-balancer.ru.md) | [EN](operations/deployment-remote-balancer.md) |
| `operations/deployment-remote-balancer.ru.md` | [RU](operations/deployment-remote-balancer.ru.md) | [EN](operations/deployment-remote-balancer.md) |
| `operations/deployment-troubleshooting.md` | [RU](operations/deployment-troubleshooting.ru.md) | [EN](operations/deployment-troubleshooting.md) |
| `operations/deployment-troubleshooting.ru.md` | [RU](operations/deployment-troubleshooting.ru.md) | [EN](operations/deployment-troubleshooting.md) |
| `operations/model-8gb.md` | [RU](operations/model-8gb.ru.md) | [EN](operations/model-8gb.md) |
| `operations/model-share.md` | [RU](operations/model-share.ru.md) | [EN](operations/model-share.md) |
| `operations/model-share.ru.md` | [RU](operations/model-share.ru.md) | [EN](operations/model-share.md) |
| `operations/ollama-agent.md` | [RU](operations/ollama-agent.ru.md) | [EN](operations/ollama-agent.md) |
| `operations/reasoning-bursts-r772.ru.md` | [RU](operations/reasoning-bursts-r772.ru.md) | - |
| `operations/runbook-tools.md` | [RU](operations/runbook-tools.ru.md) | [EN](operations/runbook-tools.md) |
| `operations/runbook-tools.ru.md` | [RU](operations/runbook-tools.ru.md) | [EN](operations/runbook-tools.md) |
| `operations/webui-auth.md` | [RU](operations/webui-auth.ru.md) | [EN](operations/webui-auth.md) |
| `releases/v0.7.216-release-notes.md` | [RU](releases/v0.7.216-release-notes.ru.md) | [EN](releases/v0.7.216-release-notes.md) |
| `releases/v0.7.216-release-notes.ru.md` | [RU](releases/v0.7.216-release-notes.ru.md) | [EN](releases/v0.7.216-release-notes.md) |
| `releases/v0.7.217-release-notes.md` | [RU](releases/v0.7.217-release-notes.ru.md) | [EN](releases/v0.7.217-release-notes.md) |
| `releases/v0.7.217-release-notes.ru.md` | [RU](releases/v0.7.217-release-notes.ru.md) | [EN](releases/v0.7.217-release-notes.md) |
| `releases/v0.7.231-release-notes.md` | [RU](releases/v0.7.231-release-notes.ru.md) | [EN](releases/v0.7.231-release-notes.md) |
| `releases/v0.7.231-release-notes.ru.md` | [RU](releases/v0.7.231-release-notes.ru.md) | [EN](releases/v0.7.231-release-notes.md) |
| `releases/v0.7.232-release-notes.md` | [RU](releases/v0.7.232-release-notes.ru.md) | [EN](releases/v0.7.232-release-notes.md) |
| `releases/v0.7.232-release-notes.ru.md` | [RU](releases/v0.7.232-release-notes.ru.md) | [EN](releases/v0.7.232-release-notes.md) |
| `releases/v0.7.235-release-notes.md` | [RU](releases/v0.7.235-release-notes.ru.md) | [EN](releases/v0.7.235-release-notes.md) |
| `releases/v0.7.235-release-notes.ru.md` | [RU](releases/v0.7.235-release-notes.ru.md) | [EN](releases/v0.7.235-release-notes.md) |
| `releases/v0.7.236-release-notes.md` | [RU](releases/v0.7.236-release-notes.ru.md) | [EN](releases/v0.7.236-release-notes.md) |
| `releases/v0.7.236-release-notes.ru.md` | [RU](releases/v0.7.236-release-notes.ru.md) | [EN](releases/v0.7.236-release-notes.md) |
| `releases/v0.7.237-release-notes.md` | [RU](releases/v0.7.237-release-notes.ru.md) | [EN](releases/v0.7.237-release-notes.md) |
| `releases/v0.7.237-release-notes.ru.md` | [RU](releases/v0.7.237-release-notes.ru.md) | [EN](releases/v0.7.237-release-notes.md) |
| `releases/v0.7.238-release-notes.md` | [RU](releases/v0.7.238-release-notes.ru.md) | [EN](releases/v0.7.238-release-notes.md) |
| `releases/v0.7.238-release-notes.ru.md` | [RU](releases/v0.7.238-release-notes.ru.md) | [EN](releases/v0.7.238-release-notes.md) |
| `releases/v0.7.239-release-notes.md` | [RU](releases/v0.7.239-release-notes.ru.md) | [EN](releases/v0.7.239-release-notes.md) |
| `releases/v0.7.239-release-notes.ru.md` | [RU](releases/v0.7.239-release-notes.ru.md) | [EN](releases/v0.7.239-release-notes.md) |
| `releases/v0.7.240-release-notes.md` | [RU](releases/v0.7.240-release-notes.ru.md) | [EN](releases/v0.7.240-release-notes.md) |
| `releases/v0.7.240-release-notes.ru.md` | [RU](releases/v0.7.240-release-notes.ru.md) | [EN](releases/v0.7.240-release-notes.md) |
| `releases/v0.7.241-release-notes.md` | [RU](releases/v0.7.241-release-notes.ru.md) | [EN](releases/v0.7.241-release-notes.md) |
| `releases/v0.7.241-release-notes.ru.md` | [RU](releases/v0.7.241-release-notes.ru.md) | [EN](releases/v0.7.241-release-notes.md) |
| `releases/v0.7.242-release-notes.md` | [RU](releases/v0.7.242-release-notes.ru.md) | [EN](releases/v0.7.242-release-notes.md) |
| `releases/v0.7.242-release-notes.ru.md` | [RU](releases/v0.7.242-release-notes.ru.md) | [EN](releases/v0.7.242-release-notes.md) |
| `releases/v0.7.243-release-notes.md` | [RU](releases/v0.7.243-release-notes.ru.md) | [EN](releases/v0.7.243-release-notes.md) |
| `releases/v0.7.243-release-notes.ru.md` | [RU](releases/v0.7.243-release-notes.ru.md) | [EN](releases/v0.7.243-release-notes.md) |
| `releases/v0.7.244-release-notes.md` | [RU](releases/v0.7.244-release-notes.ru.md) | [EN](releases/v0.7.244-release-notes.md) |
| `releases/v0.7.244-release-notes.ru.md` | [RU](releases/v0.7.244-release-notes.ru.md) | [EN](releases/v0.7.244-release-notes.md) |
| `releases/v0.7.245-release-notes.md` | [RU](releases/v0.7.245-release-notes.ru.md) | [EN](releases/v0.7.245-release-notes.md) |
| `releases/v0.7.245-release-notes.ru.md` | [RU](releases/v0.7.245-release-notes.ru.md) | [EN](releases/v0.7.245-release-notes.md) |
| `releases/v0.7.246-release-notes.md` | [RU](releases/v0.7.246-release-notes.ru.md) | [EN](releases/v0.7.246-release-notes.md) |
| `releases/v0.7.246-release-notes.ru.md` | [RU](releases/v0.7.246-release-notes.ru.md) | [EN](releases/v0.7.246-release-notes.md) |
| `releases/v0.7.247-release-notes.md` | [RU](releases/v0.7.247-release-notes.ru.md) | [EN](releases/v0.7.247-release-notes.md) |
| `releases/v0.7.247-release-notes.ru.md` | [RU](releases/v0.7.247-release-notes.ru.md) | [EN](releases/v0.7.247-release-notes.md) |
| `releases/v0.7.248-release-notes.md` | [RU](releases/v0.7.248-release-notes.ru.md) | [EN](releases/v0.7.248-release-notes.md) |
| `releases/v0.7.248-release-notes.ru.md` | [RU](releases/v0.7.248-release-notes.ru.md) | [EN](releases/v0.7.248-release-notes.md) |
| `releases/v0.7.611-release-notes.md` | [RU](releases/v0.7.611-release-notes.ru.md) | [EN](releases/v0.7.611-release-notes.md) |
| `releases/v0.7.611-release-notes.ru.md` | [RU](releases/v0.7.611-release-notes.ru.md) | [EN](releases/v0.7.611-release-notes.md) |
| `releases/v1.0-rc2-release-notes.md` | [RU](releases/v1.0-rc2-release-notes.ru.md) | [EN](releases/v1.0-rc2-release-notes.md) |
| `releases/v1.0-rc2-release-notes.ru.md` | [RU](releases/v1.0-rc2-release-notes.ru.md) | [EN](releases/v1.0-rc2-release-notes.md) |
| `releases/v1.0-smoke-checklist.md` | [RU](releases/v1.0-smoke-checklist.ru.md) | [EN](releases/v1.0-smoke-checklist.md) |
| `releases/v1.0-smoke-checklist.ru.md` | [RU](releases/v1.0-smoke-checklist.ru.md) | [EN](releases/v1.0-smoke-checklist.md) |
| `docs/webui/image/share-bundle.md` | - | [EN](webui/image/share-bundle.md) |
| `docs/webui/image/test-help.md` | - | [EN](webui/image/test-help.md) |
| `docs/webui/monitor/fans.md` | - | [EN](webui/monitor/fans.md) |
