# Глобальное исключение бэкенда: план до включения

**Дата:** 2026-12-26
**Статус:** P0 shadow-классификация (R1196/R1197/R1199); P1 (R1198, R1199);
P2 (R1200, R1201, R1205 image/media VRAM pools); P3 начат (R1202);
P4 (R1203 client inventory, R1204 background schedulers, R1206 model
presence/catalog, R1209 split llama observation/client lists); P3 drain-путь
подтверждён unit-тестом R1207; P5 rollback-флаг R1208
(`LB_BACKEND_DISABLED_SCOPE=selection`, default global); R1210 geometry/KV
eligibility (size/layers/KVPlan/coldLoad/window/presence); R1211 cluster
physical/eligible capacity totals; R1212 shared-GPU dedup; R1213 немедленный
layout-reconcile после toggle (capacity plans видят новый donor set); R1214
документация feature-switch и live-проверка imageworker (disabled/shadow/client
list/restore); R1215 full-suite fixes (env passthrough и R1120 lock-free size/
geometry); R1216 disabled donor не поднимается как producer и не
перезапускается layout-heal; необходим live-прогон на реальном доноре
(отдельное решение) и финальный аудит.
**Тема:** «Не использовать бэкенд» должен означать глобальное исключение, а не
только фильтр селектора.

## 0. Главный вывод

Фича «не использовать бэкенд» **уже есть** в R250:

- поле `Backend.Disabled` (+ `DisabledReason`, `DisabledAt`);
- `GET/POST/PUT /api/v1/backends/{id}/enabled`;
- кнопка в таблице «Объединение бэкендов» и чекбокс в панели групп;
- сохранение в `state.json` и `runtime-overrides/backend-disabled.json`;
- фильтрация основных селекторов и часть тестов.

Но её текущая семантика — **только выбор**: узел остаётся `healthy` и
продолжает учитываться в памяти, кэше, RPC-раскладке, донорах, репликах,
автозагрузке и части клиентских списков моделей. R250-документация
сознательно говорит о селекторе и предупреждает о session stickiness. Поэтому
задача — не добавить второй флаг, а **расширить существующий `Disabled` до
глобального контракта** и провести это по всем слоям.

## 1. Что сломается, если добавить только селектор

Сейчас уже есть реальные дыры, а не только будущие:

1. **Донор остаётся донором.** `buildDonorIndexLockedR304` и
   `layoutDonorServers`/`donorServersFromBindingsR862` не проверяют
   `Disabled`. Мастер может получить `rpcServers` с выключенным донором,
   а воркер — считать его VRAM/RAM в memfit.
2. **sharded-группы суммируют выключенных.** `backendgroup.state` складывает
   `VRAMFreeMB/VRAMTotalMB` всех участников до проверки регистрации/здоровья;
   `shardedFitR92` может выбрать sharded из-за «фантомной» памяти.
3. **Память/fit/placement не знают о флаге.** `placementFitForModel`,
   `freeBackendsForReplicationR379`, `planCandidatesR96`, `setup_plan`,
   `prewarm_controller`, `model_instance_controller` и `getClusterState`
   считают disabled-узлы доступными.
4. **Data plane обходит селектор.** `findLeastLoadedOnDisk` (generic
   `selectBackend` stage 3c), sticky sessions, `tryAcquireSlotForModel`,
   llama direct helpers/failover, Ollama fallback, auto-pull и часть
   read/management endpoints не проверяют `Disabled`.
5. **Клиентские списки моделей** (`/api/tags`, `/api/models`, `/api/ps`,
   `/v1/models`, `/api/show`) включают модели с disabled-узлов.
6. **Health/inventory:** disabled-нормальный узел считается `healthy` в
   `GetClusterState`, `/api/v1/health`, `/api/v1/health/detailed`,
   `/api/v1/metrics`. Это допустимо как «транспорт здоров», но не как
   «доступен для работы».
7. **Кэши/геометрия KV:** `sizeForModel`, `kvPlanForModelR900`,
   `layersForModel`, `coldLoadGeometryR659`, `modelWindowFactsR872` читают
   все копии, иногда «первая из map» — disabled-копия может менять
   окно/размер/слои.
8. **Картинки/медиа:** `imageResources.poolFreeVRAM`, `textNeighbourIDs`
   и медиа-гейты учитывают VRAM disabled-узлов.
9. **WebUI:** тумблер есть, но `backendsEqual` не сравнивает
   `disabled`/`disabledReason`/`disabledSince`, поэтому после переключения
   строка может не обновиться. Причина/время не показываются, а disabled+
   unhealthy может пропасть из-за обычного фильтра списка.
10. **Persistence:** `persisted: true` возвращается и без доступного
    sidecar-store; reapply-loop не стартует, если на старте файл sidecar
    отсутствовал. Roles/disabled применяются в порядке «сначала роли, потом
    disabled», поэтому начальная раскладка может успеть увидеть узел.
11. **Ghost reaper:** выключенный узел без роли всё ещё может быть удалён
    как «призрак», хотя обещание «оставить в списке для настройки» требует
    защиты.

## 2. Контракт, который нужно зафиксировать

`Disabled` — это **решение оператора об использовании**, а не статус
транспорта. `healthy` остаётся здоровьем probes. Нельзя смешивать три
понятия:

| Понятие | Смысл | Где используется |
|---|---|---|
| `observed` | узел виден, health/metrics доступны | наблюдение, панель, диагностика |
| `eligible` | узел можно выбирать для новой работы/планирования | routing, placement, prewarm, replication, donor, capacity |
| `reserved` | память/слои уже реально заняты | активная раскладка, загруженные модели, RPC-донор |

Предлагаемые предикаты (имена — черновые, для плана):

- `UsableForTraffic` = `!Disabled` + существующие проверки доступности
  (healthy/empty status по текущим правилам) + не group worker/donor для
  самостоятельного хоста.
- `UsableForPlacement` = `UsableForTraffic` + не резервный участник
  раскладки/донор для своей копии.
- `UsableForDonor` = `!Disabled` + `healthy` + явная роль/привязка донора.
- `UsableForCapacity` = capacity, которую можно показывать как **доступную
  новым планам**; физическая память disabled-узла сюда не входит.
- `AdminAllowed` = просмотр/конфигурация/диагностика/выгрузка остаются
  доступны; **новая** загрузка/автозагрузка — только по явному force или
  запрещены (решение оператора).

Главное правило: **никакой код не должен считать `StatusHealthy` синонимом
доступности**. Для нового выбора/планирования нужен явный `Disabled`-предикат;
для уже занятых ресурсов — отдельный `reserved`.

## 3. Память и доноры: ключевая развилка

Нельзя просто «вычесть disabled-узел из суммы». Если на нём уже лежат слои
RPC-мастера или загружены модели, физическая память занята; вычитание
доступного без перестройки раскладки завысит свободное место и может привести
к OOM.

Поэтому предлагается разделить:

- `PhysicalInventory` — все узлы, включая disabled; для панели/диагностики;
- `EligibleCapacity` — только `UsableForCapacity`; идёт в fit/placement/load
  plan/capacity lease;
- `ReservedByLayout` — донорские слои и загруженные модели, включая
  disabled-донора, пока раскладка не перестроена.

Правила:

1. Disabled-узел не попадает в `EligibleCapacity`, в donor-списки, в
   `rpcServers` новых загрузок, в placement/replication/prewarm.
2. Если узел был донором активной раскладки, `Disabled` сначала означает
   «не использовать для новых планов»; существующий `rpcServers` мастера
   обязан быть перестроен до того, как его remote-capacity исчезнет из
   бюджета. До завершения перестройки мастер помечается
   `layout_degraded/ineligible_for_new_plans`, а его память не показывается
   как свободная.
3. Загруженные модели на disabled-узле **не выгружаются автоматически**:
   текущие запросы доигрываются, но новые в этот узел не идут. Оператору
   показывается, что модель осталась в памяти.
4. Disabled-кэш/MoE-cache и KV не входят в глобальные доступные totals; это
   физический шум узла, а не ресурс кластера. Для нового планирования
   используется только eligible-снимок.
5. Отключение меняет `capacityGeneration`/инвалидирует capacity plans (lease
   до 5 минут) и RPC snapshot-кэши. Без этого старый план продолжит
   «занимать» память по старому составу.
6. Для RPC-донора нужен отдельный безопасный сценарий: либо отказ в
   переключении, пока раскладка активна (409 с причиной), либо
   авто-дрейн/перестройка с явным статусом. Рекомендуемый вариант —
   авто-дрейн: `Disabled` применяется сразу к новым планам, старые запросы
   доигрываются, layout-guard получает задачу снять донора; до её
   завершения мастер не получает новые загрузки. Это надо решить до
   реализации.

## 4. Health и агрегаты

- `Status`/`healthy` не трогать: disabled-узел может быть healthy транспортом.
- Добавить отдельные агрегаты (`usableBackends`, `excludedBackends`) и
  показывать их в `/api/v1/cluster`, `/api/v1/health/detailed`,
  `/api/v1/metrics`; `HealthyBackends` оставить транспортным, иначе
  «healthy, но исключён» снова станет неотличим.
- В `BackendHealth`/`BackendMetrics` добавить `excluded` +
  `exclusionReasons` (например, `disabled_by_operator`, `not_healthy`,
  `donor_role`, `group_worker`, `layout_reserved`). UI сможет объяснить,
  почему узел не выбран.
- Health probes для disabled-узлов можно продолжать (наблюдаемость) или
  выборочно остановить; в любом случае они не должны влиять на
  availability/score. Решение зафиксировать в плане API.

## 5. Фазы и ворота

### P0 — Контракт, аудит и shadow-режим

- Зафиксировать предикаты и список разрешённых операций.
- Добавить **shadow/audit**: вычислять, какие решения изменились бы при
  глобальном исключении, писать в лог/диагностику, не менять поведение.
- Собрать тестовую матрицу: disabled+healthy, disabled+unhealthy,
  empty status, sticky session, donor/layout, capacity, placement, replication,
  prewarm, client inventory, image/media, WebUI refresh, restart persistence.
- Ворота: аудит показывает все текущие обходы; нет silent write.

### P1 — Ядро eligibility и data plane

- Единый предикат/`BackendUsePolicy` и структурный тест, запрещающий новые
  места, которые читают только `StatusHealthy` (аналог R304 для donor
  call-sites).
- Закрыть: `findLeastLoadedOnDisk`/generic select, sticky sessions,
  `tryAcquireSlotForModel`, llama direct helpers/failover, Ollama fallback,
  auto-pull, stale-snapshot load, read/management fallback.
- WebUI: `backendsEqual` + disabled/reason/since, truthful refresh, admin-only
  controls; показ причины и времени.
- Ворота: новые запросы не попадают на disabled ни одним data-plane путём;
  R250-тесты + новые structural tests.

### P2 — Память, capacity и placement

- Разделить physical/eligible/reserved снимки; все fit/placement/capacity
  агрегаты используют eligible.
- Исправить `placementFitForModel`, `backendgroup.state`/`shardedFitR92`,
  `planCandidatesR96`, `setup_plan`, `prewarm`, `model_instance_controller`,
  `freeBackendsForReplicationR379`, `backendsWithModelLoadedFiltered`,
  `cluster_state` totals, image/media VRAM pools.
- Геометрия/KV: `sizeForModel`, `kvPlanForModelR900`, `layersForModel`,
  `coldLoadGeometryR659`, `modelWindowFactsR872`, `modelPresence` должны
  брать только eligible-копии; stale-каталог disabled-узла не должен менять
  окно/размер.
- Инвалидация capacity plans/RPC snapshots на toggle.
- Ворота: сравнение physical vs eligible; disabled-модель не считается fit,
  local model footprint не завышает и не занижает available; live-прогон.

### P3 — RPC-доноры, группы и привязки

- Исключить disabled masters/donors из `buildDonorIndexLockedR304`,
  `layoutDonorServers`, `donorServersFromBindingsR862`,
  `EnsureRPCLayout*`, `EnsureRPCNodeServing`, `filterReadyDonorsR900`,
  `layout_heal`, `bindings`, derived role groups.
- Отдельный безопасный сценарий отключения донора: drain/relayout,
  `layout_reserved` до снятия слоёв, 409/предупреждение при активной
  раскладке (выбрать политику).
- Запретить или явно помечать binding/role для disabled; существующие
  привязки сохранять для повторного включения.
- Ворота: ни один новый `rpcServers` не содержит disabled; активная
  раскладка не теряет capacity без «draining»-состояния; второй стенд —
  только после отдельного решения оператора.

### P4 — Клиентские списки и фоновые планировщики

- `getLlamaCppBackends` разделить на «наблюдение» (поллер) и «клиентские
  модели» (only eligible); `/api/tags`, `/api/models`, `/api/ps`,
  `/v1/models`, `/api/show`, auto-pull, Ollama router, image catalog,
  autosuggest/apply — только eligible.
- Операторский каталог оставить с пометкой excluded.
- Пометить/запретить фоновые prewarm/replication/model-instance на disabled.
- Ворота: клиент не видит модель «только на disabled»; оператор видит узел
  и причину.

### P5 — Глобальный default и удаление временных развилок

- Включить глобальную семантику по умолчанию; оставить feature-flag
  (`LB_BACKEND_DISABLED_SCOPE=selection|global` или аналог) для быстрого
  отката на один релиз.
- Обновить docs (`use-off`, `rpc-layout-rules`, `feature-switches`,
  `request-lifecycle`, WebUI help), API-таблицы и i18n.
- Ворота: полный набор тестов, live-стенд, откат флагом/включением узла,
  ноль 500/OOM/ложных 503.

## 6. Тестовая матрица

Обязательные тесты до включения:

1. `disabled && healthy` не выбирается ни одним data-plane selector/fallback.
2. `disabled && offline/unhealthy` не ломает классификацию health.
3. Sticky session: новая реплика/запрос не идут на disabled; старый запрос
   доигрывается или получает явный reroute-контракт.
4. Disabled standalone с загруженной моделью: модель не в клиентском
   списке; её память не в eligible; оператор видит предупреждение.
5. Disabled donor: не попадает в новый `rpcServers`; активная раскладка
   переходит в draining/relayout; capacity не завышена.
6. Sharded/replicated/prewarm/model-instance: disabled не учитывается в
   фите и не получает загрузку.
7. KV/geometry: disabled-копия с другим окном не меняет планируемый
   `NeedMB`/n_ctx.
8. Image/media VRAM и shared-GPU neighbour: disabled не считается.
9. Persistence: toggle переживает restart; sidecar missing/store unavailable;
   roles/disabled restore order; reapply loop; toggle invalidates plans.
10. WebUI: toggle от admin, reason/time, disabled badge, immediate refresh
    `backendsEqual`, external change; merge checkbox admin-only.
11. Health metrics: `healthyBackends` vs `usableBackends` раздельно;
    disabled не делает overall unhealthy.
12. Structural guard: новый селектор без `Disabled`-проверки валит тест.

## 7. Риски и меры

| Риск | Мера |
|---|---|
| Завышение свободной памяти при вычитании disabled с занятыми слоями | physical/eligible/reserved; donor drain; не считать remote capacity до relayout |
| OOM/503 на активной раскладке после отключения донора | drain/relayout + `layout_reserved`, не мгновенное удаление |
| Session stickiness продолжает вести новые ходы на disabled | reroute на уровне сессии/очереди; тест |
| Кэши каталога/метрик/VRAM остаются старыми | generation bump, invalidate, TTL сброс |
| Слишком широкое скрытие ломает администрирование | disabled остаётся в операторском списке, admin read/config/unload разрешены |
| Два флага/два смысла | только R250 `Disabled`; добавить `usable`/`excluded` как вычисляемые поля, не как второй переключатель |
| WebUI не обновляется | исправить `backendsEqual`; WS/poll + явный refresh |
| Ghost reaper удаляет disabled | защитить disabled от авто-удаления, пока флаг/роль/конфиг |

## 8. Открытые решения оператора

До реализации нужно подтвердить:

1. **Донор при активной раскладке:** запрещать disable (409) или
   автоматически drain/relayout? Рекомендуется drain/relayout с явным
   `layout_reserved`.
2. **Административные операции:** разрешать `show`/`unload`/`delete`/
   диагностику на disabled; новую загрузку — только explicit force или
   запрещать?
3. **Health probes:** продолжать опрашивать disabled для наблюдения (не
   считать доступным) или прекращать?
4. **Уже загруженные модели:** оставлять в памяти (как R250), показывать
   предупреждение; выгрузка — отдельное действие.
5. **Session stickiness:** новые ходы закреплённой сессии должны получать
   другой узел/ошибку или ждать освобождения? Рекомендуется reroute new
   turns, текущий streaming доигрывается.

## 9. Решение сейчас

Пока код не меняем. Сначала нужен shadow/audit и подтверждение контракта,
потому что текущий R250 — это осознанно только selector; глобальное
исключение затрагивает память, RPC-раскладку, репликацию и клиентские
списки. Включать глобальную семантику одним переключателем без P0–P3 —
вероятный каскад 503/OOM и скрытых отказов.

## 10. Решения оператора (2026-12-26)

1. **Порядок включения:** сначала shadow/audit без изменения поведения;
   только после разбора расхождений — глобальная семантика.
2. **Disabled RPC-донор при активной раскладке:** авто-drain и перестройка
   раскладки. Новые планы сразу без донора; старые запросы доигрываются;
   мастер получает `layout_reserved`/`layout_degraded` до завершения
   relayout; его память не показывается свободной до снятия слоёв.
3. Остальные открытые вопросы (health probes, admin-операции, судьба
   загруженных моделей и session stickiness) фиксируются на этапе P0; план
   предлагает варианты в §8.
