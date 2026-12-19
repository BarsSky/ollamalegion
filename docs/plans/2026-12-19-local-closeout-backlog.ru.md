# R911+: локальный closeout остатков, обдув и UniMate

> **Дата:** 2026-12-19 · **Статус:** активный локальный план (без проверки на втором стенде).
> **Связь:** продолжение [R910-плана](2026-12-18-r910-model-policy.md) после закрытия
> R909/R910 item 4. Второй стенд и реальная приёмка Qwen4/Cline/OpenWebUI в этот
> план не входят.

## 1. Что уже закрыто

- R909/R910 item 1–3, 5, 6 закрыты локально; `webui:r910.17`, `balancer:r910.14`.
- Legacy-заслоны `SafeForm`/`FormDirty`/`RefreshGuard` удалены, основная форма
  «Настроек» использует `settings-form-drafts.js` + `settings.formDraft`.
- GGUF special snapshot/restore и guard-era status удалены.
- Все локальные ворота на `3a4de431` зелёные (211 WebUI, полный Go,
  `run-checks.ps1`, static, live smoke 12/12, settings live-check 10/10).

## 2. Общий остаток

| Пункт | Локально закрываем? | Состояние / источник |
|---|---|---|
| Проверка/диагностика управления вентиляторами | Частично: API/UI/таргет/хосты — да; физические обороты на Windows/WSL — нет | [thermal-hosts-rework](2026-12-17-thermal-hosts-rework.md) + §3 |
| UniMate: поднять worker+engine, проверить mock и/или GPU | Да, если хватает диска/сети/весов | [ТЗ UniMate](2026-12-16-unimate-animation-service.ru.md) + §4 |
| Оптимизация страницы UniMate | Да | §4.4 |
| Совместимость клиентов/агентов R247 | Да | [R247](2026-10-26-clients-agents-contract-r247.md) |
| Vision mmproj B3/B4 | Да при наличии весов/времени | [R248](2026-10-27-mmproj-vision-and-tools-cancel-r248.md) |
| Полный `leastconn` | Да | [selection-order-plan](2026-11-17-selection-order-plan.md) |
| Оптимизатор контекста | Да | [context-optimizer](archive/2026-11-27-context-optimizer.ru.md) |
| WebUI Stage 5 Query invalidation | Да | [modern-runtime](../architecture/webui-modern-runtime.md) |
| llama.cpp CI-матрица старый/новый `LLAMA_REF` | Да (сборка и тесты); выкат на второй стенд — нет | [llama.cpp v1](archive/2026-11-14-llama-cpp-v1-upgrade.md) |
| Актуализация roadmap и baseline-долгов документации | Да | [README.md](README.md), [README.ru.md](README.ru.md) |
| Второй стенд, реальная приёмка Qwen4/Cline/OpenWebUI | Нет — вне плана | R910 §4 |
| Owner `num_ctx`/`parallel`, автоподбор под свободную копию, ручной выбор слоёв, переработка обдува, lease-приоритет/авто-владелец | Нет — продуктовые решения | R910 §4 |

## 3. Управление вентиляторами: проверка и выполнимость

### 3.1 Что показал локальный стенд 2026-12-19

- `GET /api/v1/thermal/hosts` вернул группу GPU-хоста с подписью `imageworker`;
  статус обдува пытался идти на `http://imageworker:18092/...` и получил
  `connection refused`. Это воспроизводит старый дефект: цель строится по
  короткой подписи группы, а не по реальному cppworker-хосту
  (`cppworker-gpu`). В списке также видны отдельные карточки `imageworker`,
  `mediaworker`, `trainer` — разные сервисы одной машины не сведены в один
  физический хост.
- У `ol-stack-cppworker-gpu` пуст `/sys/class/hwmon` и нет `/dev/ipmi*`;
  контейнер не видит вентиляторы хозяина.
- `LB_THERMAL_AGENT_TOKEN` не задан → агентский путь честно `locked`.
- Локальный хост — Windows + Docker Desktop (WSL2), GPU RTX 3070 8 ГБ.
  `nvidia-smi` показывает `fan.speed`, но запись оборотов через hwmon/IPMI
  недоступна; текущий `fanctl` не умеет управлять кулером NVIDIA через NVML.

### 3.2 Что реально возможно

- **hwmon (Linux):** да — если в контейнер cppworker/хостового агента
  смонтирован `/sys/class/hwmon` с правом записи и у процесса есть доступ к
  `pwmN`/`pwmN_enable`. Нужен Linux-хост и правильная физическая идентичность.
- **Supermicro/BMC IPMI:** да — при `/dev/ipmi0` + `ipmitool`, но управление
  зонами, не отдельными вентиляторами.
- **NVIDIA GPU fan:** в текущем `fanctl` не реализовано; на потребительской
  карте через NVML обычно недоступно. Для этого нужен отдельный
  Linux-драйвер/X11-инструмент или вендорский контроллер; вне локального
  Windows-стенда.
- **На текущем локальном стенде физически выставить обороты нельзя.** Можно и
  нужно проверить корректность выбора цели, API, честный статус «каналов нет»,
  отсутствие ложного `connection refused` и безопасный отказ apply/restore.

### 3.3 Проверка, которую надо закрыть

1. Ввести/подтвердить `hostId` физического хоста; не использовать Docker
   service name, container IP или один GPU UUID как ключ хоста.
2. Исправить target для cppworker: брать фактический backend-host/порт
   (`cppworker-gpu`), а не `hostLabel` группы (`imageworker`).
3. Добавить в ответ хоста поля диагностики: `target`, `workerId`,
   `controlLocked`, `channels`, `hint`; ошибка связи должна содержать точный
   URL/цель.
4. На локальном Windows/WSL-стенде принять: правильный target, HTTP-ответ
   cppworker, «каналов не найдено» с подсказкой, безопасные `apply`/`restore`
   без ложного `connection refused`; физический PWM/IPMI — только на
   Linux-хосте с реальным железом.
5. Проверить в UI: карточка одного физического хоста, корректные чипы
   воркеров, disabled/понятный статус при отсутствии каналов, отсутствие
   опасных действий при `locked`.
6. Не считать physical fan apply/restore проверенным на Windows-стенде.

## 4. UniMate: образы, тест и страница

### 4.1 Состояние

- В локальном Docker сейчас нет образов/контейнеров `unimateworker` и
  `unimate-engine`; `UNIMATE_*` в `deployments/.env` не заданы (compose
  использует defaults).
- GPU RTX 3070 8 ГБ доступна; диск для тяжёлого образа ограничен, нужна
  проверка свободного места и кэша.
- В `deployments/docker-compose.stack.yml` есть профили `unimate` и
  `unimate-engine`; worker умеет mock-режим, engine требует веса CC BY-NC 4.0.

### 4.2 План запуска и проверки

- [ ] Собрать `unimateworker` и `unimate-engine` (с корректной identity;
      base-образы по возможности из локального кэша).
- [ ] Поднять worker в mock-режиме, проверить саморегистрацию в балансере,
      `/v1/unimate/*`, `/api/unimate/*`, WebUI.
- [ ] Установить веса (`scripts/setup_unimate_engine.ps1`), включить engine
      (`UNIMATE_ENGINE_ENABLED=true`, `UNIMATE_MOCK_ENABLED=false`), проверить
      `/health`, загрузку рига, `preprocess`, `generate`, отмену и артефакты.
- [ ] Проверить реальный GPU-прогон на RTX 3070 8 ГБ; при нехватке памяти
      зафиксировать точную причину (гейт/VRAM/веса), не выдавая mock за GPU.
- [ ] Зафиксировать результат в `docs/features/unimate.ru.md` и планах.

### 4.3 Ограничения

- Если сборка engine не влезает в диск/сеть или веса не скачиваются, закрыть
  mock-контур и честно оставить GPU-приёмку незакрытой.
- Второй стенд для UniMate не требуется; проверка локальная.

### 4.4 Страница UniMate: оптимизация

Сейчас страница-legacy рисует списки через `innerHTML`:
`renderJobs` перерисовывает все задания каждые ~2.5 с, `renderAssets` — весь
список; DOM-узлы и состояние прокрутки не keyed. Выборы backend/model/asset уже
в UIState, но это не keyed-рендер.

План:

- [ ] Перевести список заданий на keyed-обновление (DOM-узлы по ID задания,
      менять только изменённые карточки/прогресс; не пересоздавать весь список).
- [ ] То же для списка ригов/ассетов: обновлять по ID, сохранять выбранный
      asset и позицию списка.
- [ ] Убрать лишние полные `innerHTML`-перерисовки при polling; оставить
      polling только пока есть активные задания/видимая страница.
- [ ] Проверить, что при обновлении прогресса не теряются кнопки отмены/скачивания
      и фокус; покрыть тестом/живым smoke.
- [ ] Замерить: число DOM-мутаций/полных перерисовок на один poll и отсутствие
      роста числа запросов.

## 4.5. Ход выполнения 2026-12-19

- **Обдув:** безопасная проверка добавлена как
  `scripts/verify_thermal_control.ps1` (только чтение; `-RequireChannels` — для
  Linux-хоста с реальным железом). Target исправлен (`cppWorkerHost`), Go-тесты
  `TestR775_SharedGPUMeansSameHost` и `TestR774p_WorkerTargetUsesBackendHost`
  зелёные. На новом `balancer:r911.1` локальный `GET /api/v1/thermal/hosts`
  больше не ходит на `imageworker:18092`: `cppWorkerHost=cppworker-gpu`,
  `agentError` пуст, `channels=0`, `hint` про hwmon/IPMI. UI «Бэкенды» показывает
  «каналы обдува не найдены…» и блокирует кнопку «Обдув»; это ожидаемо для
  Windows/WSL-хоста. Физическая проверка PWM/IPMI остаётся отдельной
  Linux-hardware задачей.
- **UniMate mock:** собран/поднят `unimateworker:r911.1`; он
  зарегистрировался в балансере. Через `/api/v1/unimate/*` проверены
  capabilities/engines/assets/jobs, загружен `tools/unimate-fixtures/humanoid.glb`
  (asset `humanoid-7232`), выполнен preprocess (20 суставов), создано задание
  `job-b8abf9f8335d` (mock, статус `done`), получены GLB/PNG артефакты; скачивание
  артефакта через балансер — HTTP 200, 5268 байт.
- **UniMate engine:** runtime base `nvidia/cuda:12.4.1-runtime-ubuntu22.04`
  загружен локально, идёт сборка `unimate-engine:r911.1` (torch/bpy);
  веса `unimate_uniml3d_f60_v3` (1.10 GB) установлены в `ol-unimate-weights`.
  Статус GPU-прогона фиксируется после сборки/запуска.
- **Страница UniMate:** списки заданий/ригов переведены на keyed-обновление
  (`syncKeyedCards`, `data-job-id`/`data-asset-id`); полный WebUI — 212/212,
  отдельный тест `unimate-page-keyed-r911.test.js` зелёный. На живом
  `webui:r911.1` карточка задания имеет `data-job-id=job-b8abf9f8335d`,
  страница без pageerror.

## 5. Порядок выполнения

1. Зафиксировать план и обновить thermal-план/каталог.
2. Закрыть локально доступную часть обдува (target/hostId/диагностика/UI),
   физический PWM/IPMI оставить как Linux-hardware acceptance.
3. Поднять и проверить UniMate worker+engine; зафиксировать mock/GPU факты.
4. Оптимизировать страницу UniMate (keyed jobs/assets, минимум перерисовок).
5. Перейти к остальным локальным пунктам общего плана в порядке:
   документация/roadmap → WebUI Stage 5 → leastconn → R247/R248 →
   context optimizer → llama.cpp CI.
6. После каждого этапа — тесты, ворота, пересборка затронутого образа и
   live-check; второй стенд не трогать.

## 6. Вне объёма

- Второй стенд и реальная приёмка Qwen4/Cline/OpenWebUI.
- R908 `on`-калибровка.
- Owner `num_ctx`/`parallel`, автоподбор под свободную копию, ручной выбор
  слоёв по донорам, функциональная переработка «Обдува по хостам»,
  lease-приоритет/авто-владелец предзагруженной копии.
- Физическое управление вентиляторами на локальном Windows/WSL-хосте без
  аппаратного доступа.
