# R900 — статистика и обновление worker из WebUI

Этот документ для офлайн-стенда без SSH/Docker на хосте: оператору доступен
только WebUI, но нужно собрать статистику и (опционально) обновить образ
worker.

## 1. Сбор статистики без доступа к хосту

WebUI → **Диагностика** → **Скачать архив диагностики**.

Архив собирается силами балансера и содержит:

- `summary.json` — версии сервисов, флаги, окно, профили, состояние кластера;
- `balancer-logs.txt/json` и `logs-meta.json`;
- `failures.json`;
- `backends/<id>.bundle.zip` — диагностический архив каждого воркера;
- `backends/<id>.info.json`, `.flags.json`, `.error.txt` — если воркер не
  ответил, причина попадает в отдельный файл;
- `README.txt`.

Это работает, даже когда прямой SSH к узлам недоступен: балансер сам ходит к
воркерам по их портам. Если воркер недоступен, в архиве остаётся
`backends/<id>.error.txt` с кодом/таймаутом — это тоже ответ для разбора.

## 2. Обновление образа worker из WebUI

Возможность **opt-in**: по умолчанию выключена. Механизм:

```text
WebUI (admin) → POST /api/v1/admin/worker/update
  → docker pull <repo>:gpu-<tag>
  → docker compose -f <project>/deployments/docker-compose.stack.yml
      --env-file <project>/deployments/.env --profile worker
      up -d --no-deps --no-build --force-recreate cppworker-gpu
```

`--profile full` теперь **только control plane** (loadbalancer+webui).
`cppworker-gpu` и `imageworker` входят в `worker`; all-in-one запускается
`--profile full --profile worker`. Поэтому пересоздание worker идёт с
`--profile worker` и не поднимает лишний балансер на удалённом воркер-хосте.

Что нужно один раз настроить на хосте:

1. Образ балансера должен содержать `docker-cli` и `docker-cli-compose`
   (в R900 они добавлены в `docker/balancer/Dockerfile`).
2. В `deployments/.env`:

   ```env
   LB_WORKER_UPDATE_PROJECT_DIR=/абсолютный/путь/к/ollamalegion
   DOCKER_GID=999
   # при необходимости:
   # LB_WORKER_UPDATE_IMAGE_REPO=registry.example/ollama-legion/cppworker
   ```

   `DOCKER_GID` — GID `docker.sock`:

   ```sh
   stat -c '%g' /var/run/docker.sock
   ```

3. Запустить/пересоздать балансер с override:

   ```sh
   docker compose -f deployments/docker-compose.stack.yml \
     -f deployments/docker-compose.worker-update.yml \
     --env-file deployments/.env --profile full up -d loadbalancer
   ```

   Override монтирует `docker.sock` и проект **по тому же абсолютному пути**,
   иначе относительные bind-тома compose (`../models`, `../config`) разрешатся
   в пути контейнера, а не хоста.

4. В WebUI: **Диагностика → Обновление образа воркера**, ввести тег
   (например `r900-sm86`) и нажать **Обновить worker**.

UI показывает статус `running/done/failed` и вывод `docker pull` /
`docker compose` (последние 64 КБ).

### Где именно работает updater (важно для удалённого worker)

Updater выполняет `docker` **на том Docker-хосте, где запущен контейнер
балансера**. Поэтому:

- **all-in-one** (`--profile full --profile worker` на одной машине): кнопка
  WebUI обновляет локальный `cppworker-gpu`; нужен docker.sock на этой машине.
- **control + remote worker** (`full` на одной машине, `worker` на другой):
  WebUI на control-машине не имеет доступа к Docker удалённого воркер-хоста.
  Кнопка на control-хосте обновит только локальный worker (если он есть).
  Для удалённого worker нужен updater **на его хосте** (локальный
  docker.sock + compose-каталог) либо отдельный удалённый updater-endpoint —
  в R900 его в профиле `worker` нет.

То есть «кнопка в WebUI» не пробрасывает Docker через сеть: доступ к Docker
должен быть на той машине, где реально живёт контейнер worker. Это осознанная
граница безопасности; не монтируйте docker.sock control-хоста в сеть ради
удалённых обновлений.

### Безопасность

`/var/run/docker.sock` даёт контейнеру балансера возможности уровня root на
хосте. Включайте только на доверенном стенде, не публикуйте admin-порт WebUI
наружу. Маршрут доступен только администратору и только POST с CSRF.
Обновляются только фиксированные repo/service; тег проверяется regex.

### Docker-группа (если балансер запущен нативно, не в контейнере)

Если `docker` CLI выполняется от обычного пользователя и вы не хотите каждый
раз использовать `sudo`:

```sh
sudo usermod -aG docker "$USER"
newgrp docker
```

После этого нужно перелогиниться (или выполнить `newgrp docker` в текущей
оболочке). Проверка:

```sh
docker ps
```

Для контейнерного варианта пользователь не нужен: используется
`group_add` из override с `DOCKER_GID`.

### Мультиархитектурный образ второго стенда

Для второго стенда нужен образ, собранный под все три архитектуры:

```text
CUDA_ARCH=75;86;120
```

Пример тега для WebUI: `r900-multiarch` (образ
`ollama-legion/cppworker:gpu-r900-multiarch`). Образ только с `86` нельзя
ставить на ASTRA/WIN (sm_75) — воркер упадёт на «no kernel image».
При обновлении через WebUI вводите тег без префикса или с `gpu-`.

### Офлайн-реестр

Если стенд не имеет доступа к registry, `docker pull` завершится ошибкой — это
будет видно в статусе. Образ можно заранее загрузить на хост (`docker load`) и
использовать локальный реестр/тег. UI не скачивает произвольные архивы.
