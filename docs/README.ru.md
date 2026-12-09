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
- **Релиз-инженер:** [выпуск v0.7.621](releases/v0.7.621-release-notes.ru.md),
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
| **Балансировка и сессии** | [RU](architecture/balancing-guide.ru.md) | [EN](architecture/balancing-guide.md) | Скоринг, выбор бэкенда, привязка сессий. |
| **RPC-координатор** | [RU](architecture/rpc-coordinator.ru.md) | [EN](architecture/rpc-coordinator.md) | Роли, состояние, лимиты RPC-вывода. |
| **Правила RPC-раскладки** | [RU](architecture/rpc-layout-rules.ru.md) | [EN](architecture/rpc-layout-rules.md) | Один коммит, архитектура, явные связки мастер-донор. |
| **Раскладка слоёв** | [RU](architecture/layer-sharding.ru.md) | [EN](architecture/layer-sharding.md) | Слои по бэкендам, контейнеры, параметры. |
| **Split GGUF** | [RU](architecture/split-gguf.ru.md) | - | Сборка модели из частей, первая часть, удаление набора. |
| **Версия llama.cpp** | [RU](architecture/llama-cpp-pin.ru.md) | - | Пин b12969 и чек-лист обновления. |
| **Правила оператора** | [RU](architecture/operator-rules.ru.md) | [EN](architecture/operator-rules.md) | Реестр OR-1...OR-12 с тестами-сторожами. |
| **Карта поведения балансера** | [RU](architecture/balancer-behavior-map.ru.md) | - | Вход, предохранители, выбор, история, RPC. |
| **Кэш префикса** | [RU](architecture/prefix-cache.ru.md) | - | Переиспользование KV и гибридная память. |
| **Окно контекста: числа** | [RU](architecture/context-numbers.ru.md) | - | Слот, суммарное окно, потолки, рост. |
| **Переключатели (флаги)** | [RU](architecture/feature-switches.ru.md) | - | Реестр флагов, включая R862-R864. |
| **Долги проекта** | [RU](architecture/debts.ru.md) | - | Осознанно не сделанное, с file:line. |
| **Агентский цикл** | [RU](architecture/agent-loop-diagnostics.ru.md) | - | Диагностика повторяющихся симптомов. |

## Эксплуатация

| Документ | Русский | English | О чём |
|---|---|---|---|
| **Compose-стек** | [RU](operations/deployment-stack.ru.md) | [EN](operations/deployment-stack.md) | Профили, токены, реестр, диагностика. |
| **Запуск с нуля** | [RU](operations/up-from-scratch.ru.md) | [EN](operations/up-from-scratch.md) | Чистая машина, идентичность, порядок запуска. |
| **Гид по compose-файлам** | [RU](operations/docker-compose-guide.ru.md) | [EN](operations/docker-compose-guide.md) | Канонический файл и исторические примеры. |
| **Сборка на чистом хосте** | [RU](operations/clean-host-build.ru.md) | - | Identity, все образы, проверки. |
| **Troubleshooting** | [RU](operations/troubleshooting.ru.md) | [EN](operations/troubleshooting.md) | Симптомы, причины, исправления. |
| **Мало места на диске** | [RU](operations/docker-disk-full.ru.md) | - | Загрузки, vhdx, чистка docker. |
| **Тюнинг модели** | [RU](operations/model-tuning-reference.ru.md) | - | Окно, KV, слои, бюджет reasoning. |
| **История и повторы** | [RU](operations/history-and-repetition.ru.md) | [EN](operations/history-and-repetition.md) | Сборка промпта, R838, reasoning, R864. |
| **Ответы дважды (R758)** | [RU](operations/repeated-answers-r758.ru.md) | [EN](operations/repeated-answers-r758.md) | Почему клиент повторяет ход. |
| **Приёмка A10 (R864)** | [RU](operations/a10-acceptance-r864.ru.md) | [EN](operations/a10-acceptance-r864.md) | Прогон и проверка архива. |
| **Ожидание reload (R771)** | [RU](operations/nctx-reload-wait-serve-r771.ru.md) | - | 503, ожидание, пропуск reload. |
| **Перенос image-bundle** | [RU](operations/image-bundle-transfer-r759.ru.md) | - | Передача bundle между узлами. |
| **Ре-экспорт GGUF** | [RU](operations/gguf-reexport.ru.md) | - | Перепаковка и метаданные. |
| **Тренер** | [RU](operations/trainer.ru.md) | - | SFT/DPO, данные, чекпоинты. |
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
| **v0.7.621 (R864/R865)** | [RU](releases/v0.7.621-release-notes.ru.md) | [EN](releases/v0.7.621-release-notes.md) | История без «получи заново», reasoning, 503, baseline. |
| **v0.7.247 (R487/R488)** | [RU](releases/v0.7.247-release-notes.ru.md) | - | Адресная отмена и кольца диагностики. |
| **v1.0** | [RU](releases/v1.0-release-notes.ru.md) | [EN](releases/v1.0-release-notes.md) | Первый стабильный контур и smoke-checklist. |

## Планы и долги

| Документ | Русский | English | О чём |
|---|---|---|---|
| **Долги WebUI** | [RU](plans/2026-12-08-webui-debts.ru.md) | - | 24 пункта, включая точные параметры загрузки. |
| **Чистка репозитория** | [RU](plans/2026-12-08-repo-cleanup.ru.md) | - | Фазы чистки перед релизом. |
| **План моста llama.cpp** | [RU](plans/2026-12-07-full-llama-control-and-rpc-cache.ru.md) | - | R1-R6: контроль, кэш, раскладка. |
| **Долги проекта** | [RU](architecture/debts.ru.md) | - | Приоритезированный реестр. |