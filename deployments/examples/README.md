# Примеры docker-compose: что текущее, что историческое

Каталог-индекс. Сами compose-файлы остаются в `deployments/` (на них ссылаются
руководства и скрипты; перенос без правки сотен ссылок ломал бы документацию).
Здесь — классификация, чтобы перед релизом было видно, что является рабочим
контрактом, а что историческим примером.

## 1. Релизный контракт (не удалять, не «пример»)

- `docker-compose.stack.yml` — единственный файл, которым выпускается и
  проверяется стек (`scripts/ci.ps1`, `release-all.ps1`, `check-image-tags.ps1`).
- `docker-compose.bundled-full.yml` — bundled-вариант «всё в одном» (используется
  скриптами запуска bundled).

## 2. Рабочие примеры под сценарии (используются скриптами)

`docker-compose.agent.yml`, `docker-compose.agent.gpu.yml`,
`docker-compose.cppworker.yml`, `docker-compose.cppworker-bundled.yml`,
`docker-compose.cppworker-bundled-with-agent.yml`, `docker-compose.full.yml`,
`docker-compose.llama.cpp.yml`, `docker-compose.llama.cpu.yml`,
`docker-compose.fanout-test.yml` — на них ссылаются `scripts/*.ps1` (проверка
сборки, тесты раскладки, запуск одиночного воркера).

## 3. Документированные примеры фич

`docker-compose.imageworker.yml`, `docker-compose.mediaworker.yml`,
`docker-compose.trainer.yml`, `docker-compose.rpc-node.yml`,
`docker-compose.ace-step.yml`, `docker-compose.cocoindex.yml`,
`docker-compose.cppworker-remote.yml`,
`docker-compose.cppworker-with-agent.yml`,
`docker-compose.cppworker-with-agent.standalone.yml`,
`docker-compose.test-stub.yml` — упоминаются в `docs/` как готовые сценарии
(worker-only, remote donor, image/media/trainer, тестовый стаб).

## 4. Что делать с историческими

- Перед удалением файла из групп 2–3 сначала обновить ссылки в `docs/` и
  `scripts/` (иначе ломаются руководства и проверки).
- Дубликатов по содержимому среди compose-файлов нет: каждый описывает свой
  сценарий; «лишних для сборки» только те, что не упоминаются в скриптах —
  это группа 3.
- Перенос в этот каталог возможен после правки ссылок; сейчас выбран вариант
  «индекс без переноса», чтобы не ломать сотни ссылок в документации.

## 5. Проверка

`powershell -File scripts/check-image-tags.ps1` — проверяет именно релизный
`docker-compose.stack.yml`; остальные файлы на выпуск не влияют.