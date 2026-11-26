# Диск Docker Desktop заполнен: движок не стартует

## Симптом

- Docker Desktop запускается, но движок не поднимается:
  `docker version` → `Error response from daemon: Docker Desktop is unable to start`;
- `docker ps`, `docker compose up` отвечают `failed to connect to the docker API at
  npipe:////./pipe/dockerDesktopLinuxEngine`;
- в `%LOCALAPPDATA%\Docker\log\host\com.docker.backend.exe.log*`:

  ```
  service containerd failed: panic detected in containerd:
  unexpected fault address 0x7… fatal error: fault
  [signal SIGBUS: bus error code=0x2 addr=0x7…]
  go.etcd.io/bbolt/internal/common.(*Page).FastCheck(0x7…, 0x…)
  ```

- в «Моём компьютере» том, где лежит диск данных Docker, свободен «на нуле»
  (живой случай 2026-11-26: `D:` 399.98 ГБ, свободно **0.01 ГБ**).

## Причина

Это НЕ порча containerd и не сбой Docker. `containerd` держит своё метаданные в
bbolt-базе и читает её через `mmap`. Когда хост-том переполнен, файл диска данных
(`docker_data.vhdx`) не может расшириться/выделить блок, чтение страницы БД падает
SIGBUS — containerd умирает на старте, движок вслед за ним. Чинить «сломанный
containerd» бессмысленно: он корректно падает, потому что писать некуда.

Частая беда именно этого стенда: диск данных Docker лежит на том же томе, где
модели (`MODELS_DIR`) и игровые библиотеки. Сборки копят кеш и старые теги
образов (`r261126-r79x` на каждый перевыпуск), и том забивается незаметно.

## Что делать (по порядку, от мягкого к жёсткому)

1. **Измерить, а не догадываться**

   ```powershell
   powershell -NoProfile -ExecutionPolicy Bypass -File scripts\check-docker-disk.ps1
   ```

   Скрипт показывает, где лежит диск данных Docker, сколько свободно на его томе
   и (`docker system df`, если движок жив) что именно раздулось. Он ничего не
   удаляет.

2. **Если движок ещё отвечает** — освободите место изнутри:

   ```powershell
   docker builder prune -f                       # кеш сборки — самый большой кусок
   docker image prune -a --filter "until=168h"   # образы без контейнеров старше недели
   docker system df -v                           # подробно, что раздулось
   ```

   Место освободится ВНУТРИ гостевой ФС; файл `docker_data.vhdx` на хосте при
   этом не уменьшается сам.

3. **Сжать файл диска на хосте** (возвращает место тому, где лежит vhdx).
   Только при остановленном Docker и от имени администратора:

   ```
   wsl --shutdown
   diskpart
     select vdisk file="D:\Docker\disk\docker_data.vhdx"
     attach vdisk readonly
     compact vdisk
     detach vdisk
     exit
   ```

   Данные внутри диска не теряются: убираются блоки, которые гостевая ФС уже не
   использует.

4. **Если движок не поднимается вообще** (наш случай: SIGBUS при каждом старте) —
   места освободить изнутри нельзя, а сжатие требует свободного места и
   администратора. Тогда единственный путь — убрать диск данных целиком:

   ```powershell
   # Docker Desktop и WSL остановлены
   Remove-Item "D:\Docker\disk\docker_data.vhdx" -Force
   ```

   **Цена честно:** теряются ВСЕ образы, контейнеры и именованные тома Docker.
   Модели, конфиги и compose-файлы не исчезают — они в `MODELS_DIR` и в репозитории.
   Дальше стенд собирается заново:

   ```powershell
   ./scripts/release-all.ps1 -Tag r261126-rNNN -Services @('cppworker','balancer','webui','agent')
   ```

   Живой замер 2026-11-26: удаление освободило **123 ГБ**; полная пересборка
   cppworker (CUDA, три архитектуры `CUDA_ARCH=75;86;120`) идёт десятки минут —
   это нормальная цена, а не «медленный Docker».

## Профилактика

- Держать на томе диска данных Docker не меньше 10 ГБ свободно; 3 ГБ — уже авария.
- Не хранить на этом же томе ничего крупного и растущего (модели, библиотеки игр,
  архивы) — иначе снова 0 байт.
- Пересматривать старые теги образов после каждого выпуска: `docker image ls`
  копит `r261126-r79x`; `docker image prune` по возрасту снимает десятки ГБ.
- Перед длинной сборкой прогонять `scripts/check-docker-disk.ps1` (exit 1 =
  запускать сборку бессмысленно, движок упадёт так же).

## Чего делать НЕ надо

- «Чинить containerd», удалять его `meta.db`, отключать containerd-snapshotter —
  это лечит симптом другого класса сбоев и теряет данные без причины.
- Запускать `Optimize-VHD`/`diskpart compact` при работающем Docker — файл занят.
- Считать, что «Docker сломался»: в этом инциденте Docker — пострадавшая сторона,
  место кончилось у хоста.
