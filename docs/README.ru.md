# OllamaLegion - документация

> [English](README.md) | **Русский** (текущий)
>
> Книга проекта: оглавление, маршруты чтения по ролям и ссылки на разделы.
> Один документ - один файл в каталоге своей темы. `<имя>.md` - английская
> версия, `<имя>.ru.md` - русская. Прочерк `-` в колонке English означает, что
> перевод ещё не готов.

## Как читать

- **Оператор стенда:** начните с [быстрого старта](#быстрый-старт), затем
  [эксплуатация](#эксплуатация) и [troubleshooting](operations/troubleshooting.ru.md).
- **Инженер по инцидентам:** [история и повторы](operations/history-and-repetition.ru.md),
  [ответы дважды](operations/repeated-answers-r758.ru.md),
  [приёмка A10](operations/a10-acceptance-r864.ru.md).
- **Разработчик:** [архитектура](#архитектура), [правила оператора](architecture/operator-rules.ru.md),
  [правила разработки](development/style-compliance.ru.md).
- **Релиз-инженер:** [выпуск v0.7.623](releases/v0.7.623-release-notes.ru.md),
  [compose-гайд](operations/docker-compose-guide.ru.md), [долги](architecture/debts.ru.md).

## Содержание

- [Быстрый старт](#быстрый-старт)
- [Архитектура](#архитектура)
- [Эксплуатация](#эксплуатация)
- [WebUI](#webui)
- [API и справочники](#api-и-справочники)
- [Возможности](#возможности)
- [Разработка](#разработка)
- [Релизы](#релизы)
- [Планы и долги](#планы-и-долги)

## Быстрый старт

| Документ | Русский | English | О чём |
|---|---|---|---|
| **Установка и сборка** | [RU](getting-started/installation.ru.md) | [EN](getting-started/installation.md) | Требования, docker-сборка, локальная сборка, stub. |
| **Развёртывание** | [RU](getting-started/deployment.ru.md) | [EN](getting-started/deployment.md) | Профили, воркеры, окружения, порты. |
| **Конфигурация** | [RU](getting-started/configuration.ru.md) | [EN](getting-started/configuration.md) | config.json балансера, env, nginx, WebUI. |
| **Пресеты под железо** | [RU](getting-started/hardware-presets.ru.md) | [EN](getting-started/hardware-presets.md) | .env-пресеты RTX 30xx/40xx/50xx и A10. |

## Архитектура

| Документ | Русский | English | О чём |
|---|---|---|---|
| **Жизненный цикл запроса** | [RU](architecture/request-lifecycle.ru.md) | [EN](architecture/request-lifecycle.md) | Окно, причины завершения, usage, реестр отказов. |
| **Схема жизненного цикла (с диаграммами)** | [RU](architecture/request-lifecycle-guide.ru.md) | [EN](architecture/request-lifecycle-guide.md) | Пошаговая человекочитаемая схема запроса. |
| **Балансировка и сессии** | [RU](architecture/balancing-guide.ru.md) | [EN](architecture/balancing-guide.md) | Скоринг, выбор бэкенда, привязка сессий. |
| **Оценка потенциала бэкенда** | [RU](architecture/backend-potential.ru.md) | [EN](architecture/backend-potential.md) | Уровень S/A/B/C/D по железу, формула v2, границы, план калибровки. |
| **RPC-координатор** | [RU](architecture/rpc-coordinator.ru.md) | [EN](architecture/rpc-coordinator.md) | Роли, состояние, лимиты RPC-вывода. |
| **Правила RPC-раскладки** | [RU](architecture/rpc-layout-rules.ru.md) | [EN](architecture/rpc-layout-rules.md) | Один коммит, архитектура, явные связки мастер-донор. |
| **Раскладка слоёв** | [RU](architecture/layer-sharding.ru.md) | [EN](architecture/layer-sharding.md) | Слои по бэкендам, контейнеры, параметры. |
| **Split GGUF** | [RU](architecture/split-gguf.ru.md) | [EN](architecture/split-gguf.md) | Сборка модели из частей, первая часть, удаление набора. |
| **Версия llama.cpp** | [RU](architecture/llama-cpp-pin.ru.md) | [EN](architecture/llama-cpp-pin.md) | Пин v1.1.1, проверка upstream (RPC 12) и чек-лист обновления. |
| **Правила оператора** | [RU](architecture/operator-rules.ru.md) | [EN](architecture/operator-rules.md) | Реестр OR-1...OR-12 с тестами-сторожами. |
| **Карта поведения балансера** | [RU](architecture/balancer-behavior-map.ru.md) | [EN](architecture/balancer-behavior-map.md) | Вход, предохранители, выбор, история, RPC. |
| **Параметры модели и владение** | [RU](architecture/model-policy.ru.md) | [EN](architecture/model-policy.md) | Источники автозагрузки, окно на слот, владелец-чат, reasoning, ёмкость, диагностика. |
| **Рекомендации сэмплинга модели** | [RU](architecture/model-sampling-recommendations.ru.md) | [EN](architecture/model-sampling-recommendations.md) | R1092: per-model рекомендации сэмплинга, приоритет, R249 fallback, reload-политика. |
| **Кэш префикса** | [RU](architecture/prefix-cache.ru.md) | [EN](architecture/prefix-cache.md) | Переиспользование KV и гибридная память. |
| **Окно контекста: числа** | [RU](architecture/context-numbers.ru.md) | [EN](architecture/context-numbers.md) | Слот, суммарное окно, потолки, рост. |
| **Переключатели (флаги)** | [RU](architecture/feature-switches.ru.md) | [EN](architecture/feature-switches.md) | Реестр флагов, включая R862-R864. |
| **Каталог планов** | [RU](plans/README.ru.md) | - | Все планы и отчёты сессий с датами. |
| **Долги проекта** | [RU](architecture/debts.ru.md) | [EN](architecture/debts.md) | Осознанно не сделанное, с file:line. |
| **Агентский цикл** | [RU](architecture/agent-loop-diagnostics.ru.md) | [EN](architecture/agent-loop-diagnostics.md) | Диагностика повторяющихся симптомов. |
| **Agent Tool Contract** | [RU](architecture/agent-protocol-contract.ru.md) | [EN](architecture/agent-protocol-contract.md) | Канонический контракт tools/context, адаптеры и запрет agent-заплаток. |
| **Контракт безопасности цикла** | [RU](architecture/loop-safety-contract.ru.md) | [EN](architecture/loop-safety-contract.md) | Термины, порядок и инварианты R776/R887/R890/R891/R898. |
| **Канал model-facing инструкций** | [RU](architecture/prompt-instruction-channel.ru.md) | [EN](architecture/prompt-instruction-channel.md) | System-политика, запрет service text в user/tool, инвентаризация R445/R455/R832/R887/R891/R1049. |
| **Контракт JSON Schema validation** | [RU](architecture/schema-validation-contract.ru.md) | [EN](architecture/schema-validation-contract.md) | Все tools, поддерживаемое подмножество схемы, явная ошибка без невалидного tool call. |
| **Правила агентов (AGENTS.md)** | [RU](../AGENTS.md) | - | Обязательные правила для всех сессий и агентов. |

## Эксплуатация

| Документ | Русский | English | О чём |
|---|---|---|---|
| **Compose-стек** | [RU](operations/deployment-stack.ru.md) | [EN](operations/deployment-stack.md) | Профили, токены, реестр, диагностика. |
| **Запуск с нуля** | [RU](operations/up-from-scratch.ru.md) | [EN](operations/up-from-scratch.md) | Чистая машина, идентичность, порядок запуска. |
| **Гид по compose-файлам** | [RU](operations/docker-compose-guide.ru.md) | [EN](operations/docker-compose-guide.md) | Канонический файл и исторические примеры. |
| **Сборка на чистом хосте** | [RU](operations/clean-host-build.ru.md) | [EN](operations/clean-host-build.md) | Identity, все образы, проверки. |
| **Troubleshooting** | [RU](operations/troubleshooting.ru.md) | [EN](operations/troubleshooting.md) | Симптомы, причины, исправления. |
| **Мало места на диске** | [RU](operations/docker-disk-full.ru.md) | - | Загрузки, vhdx, чистка docker. |
| **Тюнинг модели** | [RU](operations/model-tuning-reference.ru.md) | [EN](operations/model-tuning-reference.md) | Окно, KV, слои, бюджет reasoning. |
| **Оптимизатор контекста** | [RU](operations/context-optimizer.ru.md) | [EN](operations/context-optimizer.md) | Выключатель, бюджеты, WebUI, аудит, справка. |
| **История и повторы** | [RU](operations/history-and-repetition.ru.md) | [EN](operations/history-and-repetition.md) | Сборка промпта, R838, reasoning, R864. |
| **Ответы дважды (R758)** | [RU](operations/repeated-answers-r758.ru.md) | [EN](operations/repeated-answers-r758.md) | Почему клиент повторяет ход. |
| **Приёмка A10 (R864)** | [RU](operations/a10-acceptance-r864.ru.md) | [EN](operations/a10-acceptance-r864.md) | Прогон и проверка архива. |
| **Ожидание reload (R771)** | [RU](operations/nctx-reload-wait-serve-r771.ru.md) | - | 503, ожидание, пропуск reload. |
| **Перенос image-bundle** | [RU](operations/image-bundle-transfer-r759.ru.md) | - | Передача bundle между узлами. |
| **Перенос моделей (R868)** | [RU](operations/model-share.ru.md) | [EN](operations/model-share.md) | Одиночный/split GGUF и bundle между узлами. |
| **Ре-экспорт GGUF** | [RU](operations/gguf-reexport.ru.md) | [EN](operations/gguf-reexport.md) | Перепаковка и метаданные. |
| **Тренер** | [RU](operations/trainer.ru.md) | [EN](operations/trainer.md) | SFT/DPO, данные, чекпоинты. |
| **Обновление донора** | [RU](operations/donor-update.ru.md) | [EN](operations/donor-update.md) | Обновление и откат образа узла. |
| **VRAM узлов раскладки** | [RU](operations/rpc-donor-vram-lifecycle.ru.md) | [EN](operations/rpc-donor-vram-lifecycle.md) | Когда освобождается VRAM. |
| **Температура GPU (R757)** | [RU](operations/gpu-temperature-r757.ru.md) | - | Порог и троттлинг. |

## WebUI

| Документ | Русский | English | О чём |
|---|---|---|---|
| **Страница «Бэкенды»** | [RU](webui/backends/README.ru.md) | - | Карточки узлов и связок, подтверждение. |
| **Роли и связки** | - | [EN](webui/backends/roles.md) | Роль против явной связки. |
| **«Не использовать»** | - | [EN](webui/backends/use-off.md) | Тумблер исключения узла. |
| **Пересканирование образов** | - | [EN](webui/image/disk-rescan.md) | Обновление инвентаря на диске. |

## API и справочники

| Документ | Русский | English | О чём |
|---|---|---|---|
| **HTTP API** | [RU](api/api.ru.md) | [EN](api/api.md) | Эндпоинты, включая связки мастер-донор. |
| **Переменные окружения** | [RU](api/env-vars.ru.md) | [EN](api/env-vars.md) | Полный список и значения по умолчанию. |
| **Метрики** | [RU](api/metrics.ru.md) | [EN](api/metrics.md) | Имена, единицы, источники. |
| **Метрики воркера** | [RU](api/cppworker-metrics-collection.ru.md) | [EN](api/cppworker-metrics-collection.md) | Как воркер собирает и отдаёт метрики. |

## Возможности

| Документ | Русский | English | О чём |
|---|---|---|---|
| **Генерация изображений** | [RU](features/image-generation.ru.md) | [EN](features/image-generation.md) | imageworker, bundle, профили. |
| **Параметры модели воркера** | [RU](features/cppworker-model-params.ru.md) | [EN](features/cppworker-model-params.md) | Как параметры доходят до llama.cpp. |
| **Аутентификация WebUI** | [RU](features/webui-auth.ru.md) | [EN](features/webui-auth.md) | Вход, роли, сессии. |
| **Агентский цикл Cline** | [RU](features/cline-agent-loop.ru.md) | [EN](features/cline-agent-loop.md) | Инструменты, thinking, история. |

## Разработка

| Документ | Русский | English | О чём |
|---|---|---|---|
| **Стиль и линты** | [RU](development/style-compliance.ru.md) | [EN](development/style-compliance.md) | Правила кода, документации, i18n. |
| **Локализация логов** | [RU](development/i18n-logs.ru.md) | [EN](development/i18n-logs.md) | i18n.T и бюджет непереведённого. |
| **CI self-hosted runner** | [RU](development/ci-self-hosted-runner.ru.md) | [EN](development/ci-self-hosted-runner.md) | Настройка раннера. |

## Релизы

| Документ | Русский | English | О чём |
|---|---|---|---|
| **v0.7.623 (R868)** | [RU](releases/v0.7.623-release-notes.ru.md) | [EN](releases/v0.7.623-release-notes.md) | Многотомный перенос split GGUF в «Поделиться моделью». |
| **v0.7.622 (R865–R867)** | [RU](releases/v0.7.622-release-notes.ru.md) | [EN](releases/v0.7.622-release-notes.md) | Структурный разбор ответа, выравнивание UTF-8, приёмка по архиву. |
| **v0.7.621 (R864/R865)** | [RU](releases/v0.7.621-release-notes.ru.md) | [EN](releases/v0.7.621-release-notes.md) | История без «получи заново», reasoning, 503, baseline. |
| **v0.7.247 (R487/R488)** | [RU](releases/v0.7.247-release-notes.ru.md) | [EN](releases/v0.7.247-release-notes.md) | Адресная отмена и кольца диагностики. |
| **v1.0** | [RU](releases/v1.0-release-notes.ru.md) | [EN](releases/v1.0-release-notes.md) | Первый стабильный контур и smoke-checklist. |

## Планы и долги

| Документ | Русский | English | О чём |
|---|---|---|---|
| **Долги WebUI** | [RU](plans/2026-12-08-webui-debts.ru.md) | - | 24 пункта, включая точные параметры загрузки. |
| **Чистка репозитория** | [RU](plans/archive/2026-12-08-repo-cleanup.ru.md) | - | Фазы чистки перед релизом. |
| **План моста llama.cpp** | [RU](plans/2026-12-07-full-llama-control-and-rpc-cache.ru.md) | - | R1-R6: контроль, кэш, раскладка. |
| **Каталог планов** | [RU](plans/README.ru.md) | - | Все планы и отчёты сессий с датами. |
| **Долги проекта** | [RU](architecture/debts.ru.md) | - | Приоритезированный реестр. |
## Полный каталог

| Документ | Русский | English |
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
