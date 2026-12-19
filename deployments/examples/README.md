# Примеры docker-compose: сценарии, не входящие в релизный контракт

Здесь лежат compose-файлы, на которые ссылается **только документация**: каждый
описывает готовый сценарий, но ни `scripts/`, ни CI, ни релизный
`docker-compose.stack.yml` на них не опираются.

Файлы перенесены сюда из `deployments/` в декабре 2026 (R864, план
`docs/plans/archive/2026-12-08-repo-cleanup.ru.md`); перенос сделан вместе с правкой
всех ссылок в `docs/`, `CHANGELOG.md`, `deployments/README.md` и в самих
`deployments/*.yml`-комментариях.

## 1. Что здесь лежит

| Файл | Сценарий | Кто ссылается |
|---|---|---|
| `docker-compose.cppworker-with-agent.yml` | cppworker + agent как sidecar к уже существующему балансеру | `docs/operations/docker-compose-guide.*`, `docs/api/cppworker-metrics-collection.*`, `docs/operations/troubleshooting.*` |
| `docker-compose.cppworker-with-agent.standalone.yml` | самодостаточный стек balancer + webui + cppworker + agent | те же руководства |
| `docker-compose.cppworker-remote.yml` | cppworker + agent к **внешнему** балансеру (пошаговый сценарий) | `docs/operations/deployment-remote-balancer.*` |
| `docker-compose.mediaworker.yml` | mediaworker (музыка/3D), профиль `media` | `docs/plans/2026-11-25-finetune-and-media-backends.md` |
| `docker-compose.cocoindex.yml` | cocoindex-code (семантический поиск по коду) | `docs/operations/docker-compose-guide.*`, `docs/operations/deployment-stack.*` |

Дубликатов по содержимому нет: каждый файл описывает свой сценарий, в релизной
сборке не участвует ни один из них.

## 2. Как запускать (после переноса)

Относительные пути внутри этих файлов (`context: ../..`, тома `../../models`,
`../../docker/...`) отсчитаны **от каталога `deployments/examples/`**. Файлы
окружения лежат в `deployments/.env*`; compose сам их не подхватит (project
directory — этот каталог), поэтому env-файл передаётся явно:

```bash
cd deployments
docker compose -f examples/docker-compose.cppworker-with-agent.yml \
  --env-file .env.cppworker-agent up -d --build
```

Из корня репозитория то же самое: `-f deployments/examples/... --env-file deployments/.env`.
Проверить конфигурацию файла можно без запуска: `docker compose --profile <p> config`.

## 3. Что осталось в `deployments/` и почему

Эти файлы тоже упоминаются в документации, но не перенесены, потому что на их
путь ссылаются не только `.md`-документы:

- `docker-compose.ace-step.yml`, `docker-compose.imageworker.yml`,
  `docker-compose.trainer.yml` — пути упоминаются в комментариях
  `docker/*/Dockerfile` и в `docker-compose.stack.yml`; правка этих файлов в
  рамках чистки запрещена, поэтому перенос оставил бы ложные пути;
- `docker-compose.rpc-node.yml` — на него ссылаются комментарии Go-кода
  (`cmd/cppworker/`, `internal/cppbackend/`) и пользовательское сообщение
  `internal/i18n/messages_cppworker_config.go`;
- `docker-compose.test-stub.yml` — им пользуется `playwright.config.js`
  (`npm run test:visual`) и `.clinerules`.

## 4. Рабочие примеры под сценарии (используются скриптами — не переносить)

`docker-compose.agent.yml`, `docker-compose.agent.gpu.yml`,
`docker-compose.cppworker.yml`, `docker-compose.cppworker-bundled.yml`,
`docker-compose.cppworker-bundled-with-agent.yml`, `docker-compose.full.yml`,
`docker-compose.llama.cpp.yml`, `docker-compose.llama.cpu.yml`,
`docker-compose.fanout-test.yml` — на них ссылаются `scripts/*.ps1` (проверка
сборки, тесты раскладки, запуск одиночного воркера).

## 5. Релизный контракт (не удалять, не «пример»)

- `docker-compose.stack.yml` — единственный файл, которым выпускается и
  проверяется стек (`scripts/ci.ps1`, `release-all.ps1`, `check-image-tags.ps1`).
- `docker-compose.bundled-full.yml` — bundled-вариант «всё в одном» (используется
  скриптами запуска bundled).

## 6. Проверка

`powershell -File scripts/check-image-tags.ps1` — проверяет именно релизный
`docker-compose.stack.yml`; файлы из этого каталога на выпуск не влияют.
Перед удалением любого файла отсюда сначала обновите ссылки в `docs/`
(иначе ломаются руководства).
