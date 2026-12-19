# Чистка репозитория перед релизом 0.7.621 (R864) — план и статус

Дата: 2026-12-08. Цель: убрать из рабочего дерева то, что не участвует в сборке
и релизе, зафиксировать дубликаты документов и затем включить гибридный вариант
док-ворот (baseline + двуязычность для внешних документов).

## Фаза 0 — выполнено (безопасно, ничего отслеживаемого не тронуто)

- Удалены временные файлы в корне: `.tmp-*` (9 шт), `release-*.log` (3),
  архивы `ollamalegion.7z`, `scripts.7z`, распакованный диагностический
  архив `.tmp-diag-a10/`, содержимое `_diag/`.
- Удалён неотслеживаемый `deployments/docker-compose.yml` (0 ссылок, нет в git).
- `git status` подтверждает: удалённых ОТСЛЕЖИВАЕМЫХ файлов нет (0).

## Фаза 1 — кандидаты на удаление/перенос (нужно решение)

1. Собранные бинарники в корне (gitignore `*.exe`, ~95 МБ):
   `balancer.exe`, `cppworker.exe`, `gguf-reexport.exe`, `mediaworker.exe`,
   `sdworker.exe`, `trainer.exe`, `mediaengine-fake.exe`. Пересобираются
   `go build`; в релизе не участвуют.
2. Артефакты сборки: `bin/` (34 МБ), `dist/` (209 МБ), `build/` (1.7 МБ).
   Проверить, использует ли их release-скрипт; иначе удалить.
3. `downloads/` в корне (0 МБ) — устаревший путь загрузок: с R863 качаем в
   `<modelsDir>/.downloads`.
4. Корневые `verify-*-r862.ps1` (4 шт) — перенести в `scripts/` (там их нет) и
   обновить ссылки в CHANGELOG/docs.
5. `Dockerfile.smoketest` (30 B) — проверить, ссылается ли кто-то; иначе удалить.

## Фаза 2 — docker-compose (22 файла в deployments/)

- `docker-compose.stack.yml` — релизный (291 ссылка), остаётся.
- Используются скриптами (11): stack, cppworker, agent, cppworker-bundled,
  cppworker-bundled-with-agent, agent.gpu, llama.cpp, llama.cpu, full,
  bundled-full, fanout-test — остаются.
- Ссылки только из документации (10): ace-step, cocoindex, cppworker-remote,
  cppworker-with-agent(.standalone), imageworker, mediaworker, rpc-node,
  test-stub, trainer. Это описания реальных сценариев — удалять только вместе
  с обновлением docs; кандидаты на перенос в `deployments/examples/` с индексом.
- `docker-compose.yml` (корень, неотслеживаемый) — удалён в фазе 0.

## Фаза 3 — документация

- `docs/releases/` — 31 файл, пары RU/EN уже есть у релизов; дубликатов по
  содержимому (одинаковый sha256) нет.
- `docs/plans/` — 99 файлов: исторические записи. Предложение: оставить в
  репозитории только планы последних двух релизов, остальные — в
  `docs/plans/archive/` (или удалить перед публичным релизом) с индексом.
- Байт-идентичных дубликатов .md не найдено; для поиска смысловых дубликатов
  (одинаковые заголовки/темы) нужен отдельный проход по title/заголовкам H1.

## Фаза 4 — гибридные док-ворота (после чистки)

1. `scripts/docs-gate-baseline.json`: список известных расхождений (RU-only
   исторические документы) + правило «baseline можно только уменьшать».
2. Патч `scripts/verify-doc-pairs.py` и `scripts/verify-docs-complete.py`:
   известное пропускается, новое валит ворота.
3. Внешние документы (README, docs/README, api, operations, webui) — держать
   двуязычными, добавляя EN-двойники; наш новый
   `docs/operations/history-and-repetition.md` уже сделан.
4. После этого — `scripts/ci.ps1` начисто и выпуск 0.7.621.
## Фаза 2 — статус на 2026-12-09 (R867, выпуск 0.7.622)

Сделано:

- **Compose-примеры:** 5 из 10 перенесены в `deployments/examples/` —
  `cocoindex`, `cppworker-remote`, `cppworker-with-agent`,
  `cppworker-with-agent.standalone`, `mediaworker`. Внутри поправлены
  относительные пути (сменился project directory), в командах документации
  добавлен явный `--env-file .env`; все пять проходят `docker compose config`.
- **Планы:** 60 исторических файлов перенесены в `docs/plans/archive/`
  (датированные ≤ 2026-11-27 и бездатные без ссылок из кода); обновлены
  95 относительных целей внутри перенесённых планов, индексы
  `docs/plans/README.md`/`README.ru.md`, ссылки в CHANGELOG и docs.
- **Долги структуры (R5/R628), нужные для зелёного CI:** 18 боевых файлов
  переименованы без `_rNNN`; `webui/js/modules/backend-merge.js` (1983 строки)
  разложен на `backend-merge.js` + `backend-merge-html.js`. Стражи
  `TestR506_NoRoundNamedProdFiles` и `TestR628_NoNewGiantFiles` зелёные,
  baseline размера не увеличивался.

Осознанно НЕ перенесено (иначе в рабочем коде остались бы ложные пути):

- 5 compose: `ace-step`, `imageworker`, `trainer` (полные пути в
  `docker/*/Dockerfile` и `docker-compose.stack.yml`), `rpc-node`
  (Go-комментарии и пользовательское сообщение i18n), `test-stub`
  (`playwright.config.js` запускает его в визуальных тестах). Это не «примеры
  для чтения», а файлы, на которые ссылаются исполняемые конфиги; перенос
  требует правки кода/конфигов и отдельной проверки визуальных тестов.
- 35 планов: на них ссылаются `*.go`, `c/bridge`, `webui/index.html`
  (подсказка оператору), `Dockerfile`, `.golangci.yml` и
  `config/media-engine-catalog.json`. Пока эти ссылки живые, перенос сделал бы
  их ложными; когда ссылки уйдут из кода — файлы можно добить тем же правилом
  ≤ 2026-11-27.
