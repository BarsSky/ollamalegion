// backend-merge.js — R102 (S6 плана 2026-10-07): окно «Объединение бэкендов».
//
// ЗАЧЕМ. План §6 (S6): выбрать 2+ бэкенда → роли (мастер/воркер) → стратегия →
// предпросмотр бюджета VRAM и трафика → dry-run → применить; плюс «Разъединить».
// Серверная часть к этому моменту готова целиком:
//   - POST /api/v1/placement/plan      — предлагаемый план с числами (матрица §8,
//                                        трафик layer/row по §3);
//   - POST /api/v1/placement/validate  — сухой прогон §7 (узлы, RPC-порты,
//                                        версии сборок, сумма VRAM, KV, трафик);
//   - GET  /api/v1/placement           — состояние + СЫРЫЕ placement и backendGroups
//                                        (нужны, чтобы не затереть чужие правила);
//   - PUT  /api/v1/placement           — применить (полная замена секций).
//
// ЧТО ДЕЛАЕТ МОДУЛЬ. Рисует панель в контейнер `#backendMergePanel` и ходит по этим
// эндпоинтам. Сам ничего не решает: стратегия, роли и вердикты приходят с сервера,
// иначе окно и резолвер разошлись бы (окно считало бы «влезает», а резолвер отдавал
// 503).
//
// ЧЕСТНОСТЬ. `persisted: false` показывается как есть: в bundled-стеке config.json
// смонтирован только для чтения, и делать вид, что настройка сохранена, нельзя.
// «Разъединить» снимает и группу, И правило модели, которое на неё ссылалось, —
// иначе после разъединения запросы к этой модели начали бы получать 503
// (стратегия есть, исполнителя нет). Об этом UI говорит прямо.
//
// Тесты: webui/js/modules/backend-merge-dom.test.js (mock DOM + mock fetch).

(function () {
    'use strict';

    var MOUNT_ID = 'backendMergePanel';
    var DEFAULT_TPS = 30;

    var state = {
        lang: 'ru',
        backends: [],
        selected: {},      // backendId -> true
        masterId: '',
        strategy: 'layer',
        model: '',
        sizeBytes: 0,
        hiddenSize: 0,
        layers: 0,
        nCtx: 0,
        plan: null,
        report: null,
        result: null,
        errorKey: '',
        busy: false,
        // R249/R250: результат последнего переключения настройки узла (роль /
        // «не использовать») и узел, по которому сейчас идёт запрос.
        roleBusy: '',
        roleHint: '',
        // R770 (2026-11-26): «роль на бэкенд + Применить».
        //
        // roleDraft — выбранные, но ЕЩЁ НЕ применённые роли (backendId → role).
        // Раньше роль уходила на сервер сразу по change; требование владельца —
        // «выбрать роль, нажать применить, и балансер запомнит статус», то есть
        // одна осознанная операция вместо N мгновенных.
        // rolePending — изменения, которые сервер принял, но держит до конца
        // генерации (GET /api/v1/backends/roles/status): без их показа нажатие на
        // занятом узле выглядело бы как «не сработало».
        roleDraft: {},
        rolePending: [],
        roleApplyBusy: false,
        roleApplyHint: '',
        flagBusy: '',
        flagHint: '',
        // R862 (2026-12-07): ЯВНАЯ связка «мастер → доноры».
        //
        // Живая жалоба владельца: «непонятно, что и как отрабатывает, есть ли реакция
        // на действия … переработать следует сразу по варианту точного выбора
        // принадлежности к мастеру донора». Поэтому окно больше не спрашивает «пусть
        // балансер решит»: оператор выбирает МАСТЕРА и конкретных ДОНОРОВ, видит
        // dryRun-отчёт (смены ролей, адреса, отказы, статусы узлов) и только после
        // явного подтверждения состав уходит на запись.
        //
        // bindings      — сохранённая карта master → [donor] (GET /api/v1/backends/bindings);
        // bindMasterId  — выбранный в окне мастер; bindSel — отмеченные доноры (черновик);
        // bindSelMaster — для какого мастера набран bindSel (иначе перезагрузка стирала
        //                 бы галочки, которые оператор ещё не применил);
        // bindPlan      — ответ dryRun (план/смены ролей/отказы) ДО подтверждения;
        // bindPlanDirty — набор меняли после проверки (план устарел, применять нельзя);
        // bindConfirm   — блок «отбивки» раскрыт: запись возможна только из него;
        // bindResult    — ответ применения (что получилось на самом деле);
        // bindStatusAt  — когда снят статус узлов (снимок статуса на экране).
        bindings: {},
        bindMasterId: '',
        bindSel: {},
        bindSelMaster: '',
        bindPlan: null,
        bindPlanDirty: false,
        bindConfirm: false,
        bindResult: null,
        bindHint: '',
        bindError: '',
        bindBusy: false,
        bindStatusAt: ''
    };

    // --- i18n и сеть ------------------------------------------------------

    function T(key, vars) {
        if (globalThis.T) { return globalThis.T(key, vars); }
        if (globalThis.I18N && globalThis.I18N.t) { return globalThis.I18N.t(key, vars); }
        return key;
    }

    function apiBase() {
        if (globalThis.WEBUI_CONFIG && globalThis.WEBUI_CONFIG.API_BASE) { return globalThis.WEBUI_CONFIG.API_BASE; }
        return '';
    }

    function authHeaders() {
        if (globalThis.Api && globalThis.Api.getAuthHeaders) { return globalThis.Api.getAuthHeaders(); }
        return { 'Content-Type': 'application/json' };
    }

    function request(method, path, body) {
        var opts = { method: method, headers: authHeaders() };
        if (body !== undefined) { opts.body = JSON.stringify(body); }
        return fetch(apiBase() + path, opts).then(function (resp) {
            return resp.text().then(function (text) {
                var parsed = null;
                try { parsed = text ? JSON.parse(text) : null; } catch (e) { parsed = null; }
                if (!resp.ok) {
                    var err = new Error((parsed && (parsed.error || parsed.message)) || ('HTTP ' + resp.status));
                    err.status = resp.status;
                    err.body = parsed;
                    throw err;
                }
                return parsed;
            });
        });
    }

    function getJSON(path) { return request('GET', path); }
    function postJSON(path, body) { return request('POST', path, body); }
    function putJSON(path, body) { return request('PUT', path, body); }

    // --- чистые функции (тестируются напрямую) ----------------------------

    function escapeHtml(s) {
        return String(s === undefined || s === null ? '' : s)
            .replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;')
            .replace(/"/g, '&quot;').replace(/'/g, '&#39;');
    }

    // groupIdFor — id группы из имени модели (тот же вид, что предлагает сервер).
    function groupIdFor(model) {
        var id = String(model || '').toLowerCase().replace(/[^a-z0-9]+/g, '-').replace(/^-+|-+$/g, '');
        if (!id) { id = 'model'; }
        return 'group-' + id.slice(0, 48);
    }

    function selectedIDs(st) {
        return Object.keys(st.selected).filter(function (id) { return st.selected[id]; });
    }

    // buildGroup — композиция из состояния формы; null, если собрать нечего.
    //
    // Правила те же, что у серверного валидатора: минимум два узла, ровно один
    // мастер, у воркеров обязателен RPC-эндпоинт. Локальная проверка нужна,
    // чтобы не гонять заведомо неполный запрос и сразу объяснить, чего не хватает.
    function buildGroup(st) {
        var ids = selectedIDs(st);
        if (ids.length < 2) { return null; }
        if (!st.model) { return null; }
        var master = st.masterId && st.selected[st.masterId] ? st.masterId : ids[0];
        var members = ids.map(function (id) {
            var backend = backendByID(st, id);
            if (id === master) { return { backendId: id, role: 'master' }; }
            return {
                backendId: id,
                role: 'worker',
                rpcEndpoint: rpcEndpointFor(backend)
            };
        });
        return {
            id: groupIdFor(st.model),
            model: st.model,
            strategy: st.strategy,
            members: members
        };
    }

    function backendByID(st, id) {
        for (var i = 0; i < st.backends.length; i++) {
            if (st.backends[i].id === id) { return st.backends[i]; }
        }
        return null;
    }

    // rpcEndpointFor — адрес RPC-сервера воркера.
    //
    // Порт по умолчанию 50052 (тот же, что предлагает серверный план): реальный
    // знает только оператор, и валидатор скажет, если порт закрыт. Угадать и
    // промолчать нельзя — поэтому значение видно в форме и его можно поправить.
    function rpcEndpointFor(backend) {
        var host = backend && backend.host ? backend.host : '';
        if (!host) { return ''; }
        return host + ':50052';
    }

    function ruleForModel(model) {
        return {
            model: model,
            strategy: 'auto',
            reason: T('merge.appliedReason'),
            auto: { prefer: ['sharded', 'single'] }
        };
    }

    // buildApplyPayload — тело PUT: текущее состояние + наша группа и правило.
    //
    // PUT заменяет секции целиком, поэтому чужие правила и группы переносятся как
    // есть: окно объединения не должно стирать настройки, которых не касается.
    function buildApplyPayload(st, current) {
        var group = buildGroup(st);
        if (!group) { return null; }
        var placement = { enabled: true, fallback: 'error' };
        if (current && current.placement) {
            Object.keys(current.placement).forEach(function (k) { placement[k] = current.placement[k]; });
        }
        placement.models = (placement.models || []).filter(function (r) { return r.model !== st.model; });
        placement.models.push(ruleForModel(st.model));

        var groups = [];
        if (current && current.backendGroups) {
            groups = current.backendGroups.filter(function (g) { return g.id !== group.id; });
        }
        groups.push(group);
        return { placement: placement, backendGroups: groups, splitRules: [] };
    }

    // buildSplitPayload — тело PUT для «Разъединить».
    //
    // Снимаем и группу, И правила моделей этой группы: оставить правило значит
    // после разъединения получить 503 на каждый запрос к модели (стратегия есть,
    // исполнителя нет). Что именно снято — возвращаем списком, чтобы UI сказал это
    // оператору, а не сделал молча.
    function buildSplitPayload(current, groupId) {
        var group = null;
        var groups = [];
        (current && current.backendGroups ? current.backendGroups : []).forEach(function (g) {
            if (g.id === groupId) { group = g; } else { groups.push(g); }
        });
        if (!group) { return null; }

        var placement = { enabled: true, fallback: 'error' };
        if (current && current.placement) {
            Object.keys(current.placement).forEach(function (k) { placement[k] = current.placement[k]; });
        }
        var removed = [];
        placement.models = (placement.models || []).filter(function (r) {
            if (r.model && group.model && r.model === group.model) { removed.push(r.model); return false; }
            return true;
        });
        return { placement: placement, backendGroups: groups, removedRules: removed };
    }

    function levelLabel(level) {
        if (level === 'error') { return T('merge.level.error'); }
        if (level === 'warning') { return T('merge.level.warning'); }
        return T('merge.level.hint');
    }

    function checkLabel(check) {
        var key = 'merge.check.' + check;
        var text = T(key);
        return text === key ? check : text;
    }

    // issuesHtml — замечания §7 с числами (сервер уже подставил их в текст).
    function issuesHtml(issues) {
        if (!issues || !issues.length) {
            return '<div class="bm-ok">' + escapeHtml(T('merge.noIssues')) + '</div>';
        }
        return '<ul class="bm-issues">' + issues.map(function (issue) {
            return '<li class="bm-issue bm-' + escapeHtml(issue.level || 'hint') + '">' +
                '<strong>' + escapeHtml(levelLabel(issue.level)) + '</strong> ' +
                '<em>' + escapeHtml(checkLabel(issue.check)) + '</em>: ' +
                escapeHtml(issue.text || '') + '</li>';
        }).join('') + '</ul>';
    }

    // trafficOf — где лежат оценки трафика.
    //
    // СЕРВЕР ОТДАЁТ ИХ ПО-РАЗНОМУ, и это ловушка: /api/v1/placement/plan кладёт
    // traffic внутрь элемента plans[] (у каждой модели он свой), а элемент плана
    // отдельно — на верхнем уровне. Раньше модуль читал только верхний уровень, и
    // числа просто не появлялись в окне (поймано тестом).
    function trafficOf(plan) {
        if (!plan) { return null; }
        if (plan.traffic) { return plan.traffic; }
        if (plan.plans && plan.plans.length && plan.plans[0].traffic) { return plan.plans[0].traffic; }
        return null;
    }

    // trafficHtml — числа §3 для обеих стратегий: между layer и row оператор
    // выбирает по процентам и секундам, а не «на глаз».
    function trafficHtml(plan) {
        var traffic = trafficOf(plan);
        if (!traffic) { return ''; }
        var layer = traffic.layer || {};
        var row = traffic.row || {};
        function line(name, est) {
            if (!est || !est.known) { return ''; }
            var percent = typeof est.tokenOverheadPercent === 'number' && est.tokenOverheadPercent >= 0
                ? est.tokenOverheadPercent.toFixed(1) + ' %' : '?';
            var prefill = typeof est.prefillMs === 'number' ? (est.prefillMs / 1000).toFixed(1) + ' s' : '?';
            return '<li>' + escapeHtml(name) + ': ' +
                escapeHtml(T('merge.tokenOverhead')) + ' ' + escapeHtml(percent) + ', ' +
                escapeHtml(T('merge.prefill')) + ' ' + escapeHtml(prefill) + '</li>';
        }
        var rows = line(T('merge.traffic.layer'), layer) + line(T('merge.traffic.row'), row);
        if (!rows) { return ''; }
        return '<div class="bm-traffic"><strong>' + escapeHtml(T('merge.traffic')) + '</strong><ul>' + rows + '</ul></div>';
    }

    // assignedBackendIDs — узлы, уже входящие в ДРУГИЕ группы раскладки.
    //
    // R249 (2026-10-28): живая жалоба — в таблице оставались узлы, уже
    // назначенные в группу, и повторное добавление донора второму мастеру
    // проходило в UI и падало на сервере при «Применить». Возвращаем карту
    // backendId -> id группы, ЧТОБЫ отфильтровать такие строки (участники
    // текущей группы остаются видимыми — иначе нельзя снять выбор).
    function assignedElsewhere(st) {
        var out = {};
        var current = st && st.current;
        if (!current || !Array.isArray(current.backendGroups)) { return out; }
        var own = groupIdFor(st.model);
        current.backendGroups.forEach(function (g) {
            if (!g || !g.id || g.id === own) { return; }
            (g.members || []).forEach(function (m) {
                var id = m && (m.backendId || m.id || m.backend);
                if (id) { out[id] = g.id; }
            });
        });
        return out;
    }

    function backendsHtml(st) {
        // Уже назначенные в другие группы узлы не показываем: их нельзя выбрать
        // повторно (сервер отклонит), а путаница в таблице — прямая причина
        // ошибок оператора. Выбранные в текущей группе остаются видимыми.
        var taken = assignedElsewhere(st);
        st = Object.assign({}, st, {
            backends: (st.backends || []).filter(function (b) {
                return !taken[b.id] || st.selected[b.id];
            })
        });
        if (!st.backends.length) {
            return '<div class="bm-empty">' + escapeHtml(T('merge.noBackends')) + '</div>';
        }
        // R175: таблица с ЗАГОЛОВКАМИ и штатными классами. Без шапки блок читался
        // как набор подписей вперемешку с контролами (жалоба: «стили не применились»).
        return '<table class="gguf-mp-table bm-backends"><thead><tr>' +
            '<th class="bm-col-pick"></th>' +
            '<th>' + escapeHtml(T('merge.col.node')) + '</th>' +
            '<th>' + escapeHtml(T('merge.col.host')) + '</th>' +
            '<th>' + escapeHtml(T('merge.col.type')) + '</th>' +
            '<th class="bm-col-master">' + escapeHtml(T('merge.col.master')) + '</th>' +
            '<th>' + escapeHtml(T('merge.col.role')) + '</th>' +
            // R250 (2026-10-28): «не использовать бэкенд». Колонка рядом с ролью,
            // потому что это та же категория решения: участвует ли узел в работе.
            '<th class="bm-col-use">' + escapeHtml(T('merge.col.use')) + '</th>' +
            '</tr></thead><tbody>' + st.backends.map(function (b) {
            var checked = st.selected[b.id] ? ' checked' : '';
            var isMaster = st.masterId === b.id || (!st.masterId && selectedIDs(st)[0] === b.id);
            // R250: выключенный узел виден, но НЕ выбирается: ни чекбоксом набора,
            // ни мастером. Сервер такого узла всё равно не выберет, поэтому
            // оставлять активные контролы значило бы обещать оператору больше,
            // чем балансер сделает.
            var off = !!b.disabled;
            var rowCls = off ? ' class="bm-row-off"' : '';
            var offAttr = off ? ' disabled' : '';
            var toggleBusy = st.flagBusy === b.id ? ' disabled' : '';
            var useTitle = off ? T('merge.useOffHint') : T('merge.useOnHint');
            return '<tr' + rowCls + '><td><input type="checkbox" id="bmBackend" data-backend="' + escapeHtml(b.id) + '"' + checked + offAttr + '></td>' +
                '<td>' + escapeHtml(b.id) + '</td>' +
                '<td>' + escapeHtml(b.host || '') + '</td>' +
                '<td>' + escapeHtml(b.type || '') + '</td>' +
                '<td><input type="radio" name="bmMaster" id="bmMaster" data-backend="' + escapeHtml(b.id) + '"' +
                (isMaster ? ' checked' : '') + offAttr + '></td>' +
                // R249 (2026-10-28): роль узла в раскладке. Раньше контрола не было
                // вовсе, и оператор не мог «поставить галочку донор» — серверный API
                // при этом существовал. Смена роли не блокирует панель: узел
                // поднимается в фоне, результат показываем строкой подсказки.
                '<td><select id="bmRole" data-backend="' + escapeHtml(b.id) + '">' +
                ['', 'main', 'donor', 'standalone'].map(function (r) {
                    var sel = String(b.role || '') === r ? ' selected' : '';
                    // Явная карта, а не 'merge.role.'+r: для пустого значения это дало
                    // несуществующий ключ 'merge.role.' (ловилось тестом полноты i18n).
                    var labelMap = {
                        '': T('merge.roleAuto'),
                        main: T('merge.role.main'),
                        donor: T('merge.role.donor'),
                        standalone: T('merge.role.standalone')
                    };
                    var label = labelMap[r] || r;
                    return '<option value="' + r + '"' + sel + '>' + escapeHtml(label) + '</option>';
                }).join('') + '</select></td>' +
                '<td class="bm-col-use"><label class="bm-use" title="' + escapeHtml(useTitle) + '">' +
                '<input type="checkbox" id="bmDisabled" data-backend="' + escapeHtml(b.id) + '"' +
                (off ? ' checked' : '') + toggleBusy + '> ' +
                '<span>' + escapeHtml(off ? T('merge.useOff') : T('merge.useOn')) + '</span></label>' +
                (off && b.disabledReason
                    ? '<div class="bm-use-reason">' + escapeHtml(T('merge.useReason', { reason: b.disabledReason })) + '</div>'
                    : '') +
                '</td></tr>';
        }).join('') + '</tbody></table>';
    }

    // actionHintHtml — строка результата последнего переключения (роль / «не
    // использовать», R250).
    //
    // ЖИВОЙ ПРОБЕЛ R249: подсказка о смене роли записывалась в state.roleHint, но
    // НИГДЕ не рисовалась — оператор нажимал «донор» и не видел ни результата, ни
    // причины отказа. Теперь у обеих настроек одно место вывода.
    function actionHintHtml(st) {
        var bits = [];
        if (st.roleHint) { bits.push(st.roleHint); }
        if (st.flagHint) { bits.push(st.flagHint); }
        if (!bits.length) { return ''; }
        return '<div class="bm-hint bm-action-hint" id="bmActionHint">' +
            escapeHtml(bits.join(' · ')) + '</div>';
    }

    function resultHtml(st) {
        var html = '';
        if (st.errorKey) {
            html += '<div class="bm-error">' + escapeHtml(T(st.errorKey)) + '</div>';
        }
        if (st.result && st.result.applied) {
            var persisted = st.result.persisted
                ? '<div class="bm-ok">' + escapeHtml(T('merge.persisted')) + '</div>'
                : '<div class="bm-warn">' + escapeHtml(T('merge.notPersisted')) +
                  (st.result.persistError ? ': ' + escapeHtml(st.result.persistError) : '') + '</div>';
            html += '<div class="bm-applied">' + escapeHtml(T('merge.applied')) + '</div>' + persisted;
            // R107: что именно сняли при разъединении. Раньше removedRules считались,
            // но нигде не показывались — оператор не видел, что вместе с группой ушло
            // и правило модели (иначе после разъединения были бы 503).
            if (st.splitInfo && st.splitInfo.removedRules && st.splitInfo.removedRules.length) {
                html += '<div class="bm-warn">' + escapeHtml(T('merge.removedRules')) + ': ' +
                    escapeHtml(st.splitInfo.removedRules.join(', ')) + '</div>';
            }
        }
        if (st.plan) {
            html += '<div class="bm-plan"><strong>' + escapeHtml(T('merge.planFor')) + '</strong> ' +
                escapeHtml(st.plan.model || '') + ': ' + escapeHtml(describeFirstPlan(st.plan)) + '</div>';
        }
        html += trafficHtml(st.plan);
        if (st.report) {
            html += '<div class="bm-report"><strong>' + escapeHtml(T('merge.issues')) + '</strong>' +
                issuesHtml(st.report.issues) + '</div>';
        }
        return html;
    }

    function describeFirstPlan(plan) {
        if (!plan || !plan.plans || !plan.plans.length) { return ''; }
        var item = plan.plans[0];
        var text = item.strategy || '';
        if (item.reason) { text += ' — ' + item.reason; }
        return text;
    }

    // --- выбор модели из кластера (R240) ---------------------------------
    //
    // ЖАЛОБА. Поле «Модель» было свободным текстом: имя надо было помнить и
    // вводить символ в символ, иначе группа не собиралась (модель «не найдена»).
    // При этом имена уже приходят в cluster state: у llama.cpp это
    // llamaCpp.loadedModels, у Ollama - ollama.backendCapacity.availableModels.
    // Берём их и подсказываем: datalist в поле + сколько выбранных узлов модель
    // реально видят. Свободный ввод остаётся - можно указать имя, которого в
    // кластере ещё нет (подготовка к загрузке).

    function modelNamesOf(backend) {
        if (!backend || !Array.isArray(backend.models)) { return []; }
        var seen = {};
        var out = [];
        backend.models.forEach(function (name) {
            var n = String(name || '').trim();
            if (!n || seen[n]) { return; }
            seen[n] = true;
            out.push(n);
        });
        return out;
    }

    // collectModels — модели кластера с покрытием по узлам.
    // Сортировка: сначала те, что есть на большем числе узлов (для объединения
    // это главный критерий), внутри - по имени.
    function collectModels(backends) {
        var map = {};
        (backends || []).forEach(function (b) {
            modelNamesOf(b).forEach(function (name) {
                if (!map[name]) { map[name] = { name: name, backends: [] }; }
                if (map[name].backends.indexOf(b.id) < 0) { map[name].backends.push(b.id); }
            });
        });
        return Object.keys(map).map(function (k) { return map[k]; }).sort(function (a, b) {
            return (b.backends.length - a.backends.length) || a.name.localeCompare(b.name);
        });
    }

    // modelCoverage — на скольких из выбранных узлов есть эта модель.
    // Если ничего не выбрано, считаем по всем узлам панели: так подсказка
    // помогает ещё до выбора чекбоксов.
    function modelCoverage(st, name) {
        var ids = selectedIDs(st);
        if (!ids.length) { ids = st.backends.map(function (b) { return b.id; }); }
        var have = [];
        var missing = [];
        ids.forEach(function (id) {
            var b = backendByID(st, id);
            if (modelNamesOf(b).indexOf(name) >= 0) { have.push(id); } else { missing.push(id); }
        });
        return { have: have, missing: missing, total: ids.length };
    }

    function modelCoverageText(st, name) {
        if (!name) { return ''; }
        var cov = modelCoverage(st, name);
        if (!cov.total) { return ''; }
        if (!cov.have.length) { return T('merge.modelCoverageNone'); }
        if (cov.have.length === cov.total) { return T('merge.modelCoverageAll', { total: cov.total }); }
        return T('merge.modelCoverageSome', { have: cov.have.length, total: cov.total });
    }

    function modelCoverageHtml(st) {
        var text = modelCoverageText(st, st.model);
        var cov = st.model ? modelCoverage(st, st.model) : null;
        var cls = !cov ? 'bm-model-hint'
            : (cov.have.length === cov.total ? 'bm-model-hint ok'
                : (cov.have.length ? 'bm-model-hint warn' : 'bm-model-hint bad'));
        // Контейнер рендерится всегда (пустой = hidden): иначе updateModelHint()
        // некуда писать, когда оператор начинает вводить имя после отрисовки.
        return '<div class="' + cls + '" id="bmModelHint"' + (text ? '' : ' hidden') + '>' +
            escapeHtml(text) + '</div>';
    }

    function modelOptionsHtml(st) {
        var models = collectModels(st.backends);
        if (!models.length) { return ''; }
        return models.map(function (m) {
            return '<option value="' + escapeHtml(m.name) + '" label="' +
                escapeHtml(T('merge.modelOnNodes', { count: m.backends.length })) + '"></option>';
        }).join('');
    }

    // roleOfNode — роль узла с учётом ЧЕРНОВИКА: оператор мог выбрать роль, но ещё не
    // нажать «Применить», и таблица обязана показывать именно его выбор.
    function roleOfNode(st, b) {
        var draft = st.roleDraft || {};
        return String(draft[b.id] !== undefined ? draft[b.id] : (b.role || ''));
    }

    // chipHtml — цветной ярлык статуса. Цвет несёт смысл (зелёный — работает,
    // жёлтый — работает не полностью, красный — не работает), текст — причину:
    // оператор должен отличать «процесс не запущен» от «порт не слушается».
    function chipHtml(text, kind) {
        return '<span class="bm-chip is-' + kind + '">' + escapeHtml(text) + '</span>';
    }

    // statusChipOf — состояние узла ТРЕМЯ значениями, а не сырой строкой сервера.
    // Сырое значение оставляем в скобках, чтобы не терять информацию (degraded и т.п.).
    function statusChipOf(b) {
        var status = String((b && b.status) || '');
        if (status === 'healthy') { return chipHtml(T('merge.nodes.statusHealthy'), 'ok'); }
        if (status === 'offline' || status === 'unhealthy' || status === 'down' || status === 'error') {
            return chipHtml(T('merge.nodes.statusOffline'), 'bad');
        }
        var label = T('merge.nodes.statusOther');
        return chipHtml(status ? label + ' (' + status + ')' : label, 'muted');
    }

    // rpcChipsOf — «отчитался ли RPC-узел, запущен ли процесс, слушается ли порт,
    // доступен ли он с балансера». Почему отдельными ярлыками, а не одним «ок/не ок»:
    // причины разные и лечатся по-разному (процесс не запущен / он на другом порту /
    // порт закрыт фаерволом), а known=false — вообще не ошибка узла, а отсутствие
    // отчёта. Именно эту проверку требования R862 не хватало оператору.
    function rpcChipsOf(b) {
        var node = b && b.rpcNode;
        if (!node || node.known !== true) { return chipHtml(T('merge.nodes.rpcUnknown'), 'muted'); }
        var port = node.port ? ':' + node.port : '';
        var out = [];
        out.push(node.running
            ? chipHtml(T('merge.nodes.rpcRunning'), 'ok')
            : chipHtml(T('merge.nodes.rpcStopped'), 'bad'));
        out.push(node.listening
            ? chipHtml(T('merge.nodes.rpcListening') + port, 'ok')
            : chipHtml(T('merge.nodes.rpcPortClosed'), 'warn'));
        out.push(node.reachable
            ? chipHtml(T('merge.nodes.rpcReachable'), 'ok')
            : chipHtml(T('merge.nodes.rpcUnreachable'), 'warn'));
        return out.join(' ');
    }

    // nodesCardHtml — R770/R862: «Состояние узлов» + роль на бэкенд.
    //
    // ПОЧЕМУ ОТДЕЛЬНАЯ КАРТОЧКА. Требование владельца (R770): «преобразовать к виду,
    // где у бэкенда имя, ip, тип и выбирается роль, после чего нажать применить, и
    // балансер запомнит его статус». R862 добавил в ту же таблицу ЧЕСТНЫЙ статус узла
    // (запущен ли RPC-узел, слушается ли порт, доступен ли он с балансера) и сборку:
    // без этого оператор менял роль и не понимал, почему раскладка не поехала.
    //
    // ВАЖНО: роль здесь больше НЕ решает, чей это донор. Принадлежность задаётся ЯВНО
    // в карточке связок ниже (требование R862); роль лишь говорит, может ли узел
    // принимать запросы.
    function nodesCardHtml(st) {
        var backends = st.backends || [];
        if (!backends.length) { return ''; }
        // Панель рендерится и с частичным состоянием (юнит-тесты и первый рендер
        // до загрузки бэкендов): отсутствие черновика не ошибка — его читает roleOfNode.
        var roleLabel = function (r) {
            var map = {
                '': T('merge.roleAuto'),
                main: T('merge.role.main'),
                donor: T('merge.role.donor'),
                standalone: T('merge.role.standalone')
            };
            return map[r] || r;
        };
        var rows = backends.map(function (b) {
            var current = roleOfNode(st, b);
            var pending = (st.rolePending || []).filter(function (p) { return p.backendId === b.id; })[0];
            var pendingHtml = pending
                ? '<div class="bm-hint" data-role-pending="' + escapeHtml(b.id) + '">' +
                  escapeHtml(T('merge.roles.pending', {
                      role: roleLabel(String(pending.role || '')),
                      streams: String(pending.activeStreams || 0),
                      left: String(Math.max(0, pending.waitLeftSec || 0))
                  })) + '</div>'
                : '';
            var dirty = current !== String(b.role || '');
            return '<tr data-role-row="' + escapeHtml(b.id) + '"' + (dirty ? ' class="bm-row-dirty"' : '') + '>' +
                '<td>' + escapeHtml(b.name || b.id) + '</td>' +
                '<td>' + escapeHtml(b.host || '') + '</td>' +
                '<td>' + escapeHtml(b.type || '') + '</td>' +
                // R862: статус, RPC-узел и сборка — ровно то, по чему оператор
                // понимает, поедет раскладка или нет. Без них таблица ролей была
                // «набором селектов без обратной связи».
                '<td>' + statusChipOf(b) + '</td>' +
                '<td>' + rpcChipsOf(b) + '</td>' +
                '<td>' + escapeHtml(b.llamaBuild || '—') + '</td>' +
                '<td><select class="form-control" id="bmRoleSelect-' + escapeHtml(b.id) + '" data-role-select="' + escapeHtml(b.id) + '">' +
                ['', 'main', 'donor', 'standalone'].map(function (r) {
                    return '<option value="' + r + '"' + (r === current ? ' selected' : '') + '>' +
                        escapeHtml(roleLabel(r)) + '</option>';
                }).join('') + '</select>' + pendingHtml + '</td>' +
                '</tr>';
        }).join('');
        var hint = st.roleApplyHint
            ? '<div class="bm-hint bm-action-hint" id="bmRolesResult">' + escapeHtml(st.roleApplyHint) + '</div>'
            : '';
        return '<div class="bm-roles" id="bmNodesCard">' +
            '<strong>' + escapeHtml(T('merge.roles.title')) + '</strong>' +
            '<div class="bm-hint">' + escapeHtml(T('merge.nodes.hint')) + '</div>' +
            '<div class="bm-hint">' + escapeHtml(T('merge.roles.hint')) + '</div>' +
            // Подзаголовок стола: карточка отвечает на два вопроса — «что с узлом»
            // и «какая у него роль». Первый и называет этот подзаголовок.
            '<div class="bm-subhead">' + escapeHtml(T('merge.nodes.title')) + '</div>' +
            // R862.1: обёртка со скроллом. Таблица выросла до 7 колонок (статус,
            // RPC-узел, сборка + роль), и на узком экране `table-layout: fixed`
            // от gguf-mp-table ужимал ячейки так, что селект роли выезжал за
            // карточку. Горизонтальный скролл вместо обрезки содержимого.
            '<div class="bm-table-scroll">' +
            '<table class="gguf-mp-table bm-roles-table"><thead><tr>' +
            '<th>' + escapeHtml(T('merge.col.node')) + '</th>' +
            '<th>' + escapeHtml(T('merge.col.host')) + '</th>' +
            '<th>' + escapeHtml(T('merge.col.type')) + '</th>' +
            '<th>' + escapeHtml(T('merge.nodes.col.state')) + '</th>' +
            '<th>' + escapeHtml(T('merge.nodes.col.rpc')) + '</th>' +
            '<th>' + escapeHtml(T('merge.nodes.col.build')) + '</th>' +
            '<th>' + escapeHtml(T('merge.col.role')) + '</th>' +
            '</tr></thead><tbody>' + rows + '</tbody></table></div>' +
            '<div class="bm-actions form-actions">' +
            '<button type="button" class="btn btn-primary" id="bmRolesApply"' +
            (st.roleApplyBusy ? ' disabled' : '') + '>' + escapeHtml(T('merge.apply')) + '</button>' +
            '</div>' + hint + '</div>';
    }

    // applyRolesR770 — отправить ВЫБРАННЫЕ роли одним пакетом.
    //
    // Отправляем только изменённые: сервер отвечает по каждому узлу, а лишние
    // записи «роль та же» создавали бы шум в логе и лишний пересчёт раскладки.
    function applyRolesR770() {
        var st = state;
        var roles = {};
        var changed = 0;
        (st.backends || []).forEach(function (b) {
            var draft = st.roleDraft[b.id];
            if (draft === undefined) { return; }
            if (String(draft) === String(b.role || '')) { return; }
            roles[b.id] = String(draft);
            changed++;
        });
        if (!changed) {
            st.roleApplyHint = T('merge.roles.nothing');
            render();
            return Promise.resolve(null);
        }
        st.roleApplyBusy = true;
        st.roleApplyHint = '';
        render();
        return postJSON('/api/v1/backends/roles', { roles: roles }).then(function (resp) {
            var applied = (resp && resp.applied) || [];
            var deferred = (resp && resp.deferred) || [];
            var rejected = (resp && resp.rejected) || [];
            var bits = [];
            if (applied.length) { bits.push(T('merge.roles.applied', { count: String(applied.length) })); }
            if (deferred.length) {
                bits.push(T('merge.roles.deferred', { count: String(deferred.length) }));
            }
            if (rejected.length) {
                bits.push(T('merge.roles.rejected', { count: String(rejected.length) }) + ': ' +
                    rejected.map(function (r) { return (r.backendId || '') + ' — ' + (r.error || ''); }).join('; '));
            }
            st.roleApplyHint = bits.join(' · ');
            st.roleDraft = {};
            return refreshRolesStatusR770();
        }).then(function () {
            return loadBackends();
        }).then(function () {
            st.roleApplyBusy = false;
            return render();
        }).catch(function (err) {
            st.roleApplyBusy = false;
            st.roleApplyHint = T('merge.roleFailed') + ': ' + ((err && err.message) || String(err));
            return render();
        });
    }

    // refreshRolesStatusR770 — что сервер принял, но ещё держит (занят генерацией).
    function refreshRolesStatusR770() {
        return getJSON('/api/v1/backends/roles/status').then(function (resp) {
            state.rolePending = (resp && resp.pending) || [];
            render();
            return state.rolePending;
        }).catch(function () {
            // Старый сервер без ручки статуса — не ломаем панель: ожидание просто
            // не показывается (сервер сам применит роль, когда освободится).
            state.rolePending = [];
            return [];
        });
    }

    // --- R862: ЯВНАЯ связка «мастер → доноры» -----------------------------
    //
    // Требование владельца (2026-12-07): «переработать следует сразу по варианту
    // точного выбора принадлежности к мастеру донора. И с явной отбивкой с
    // подтверждением и проверкой статуса узла».
    //
    // Отсюда три правила, которые держит весь блок ниже:
    //  1. НИЧЕГО не решается за оператора: он указывает конкретного мастера и
    //     конкретных доноров (автоподбор остался только на сервере и только для
    //     узлов без явной связки);
    //  2. перед записью — кнопка «Проверить статус и план» (POST dryRun:true), она
    //     показывает смены ролей, будущие адреса мастера, предупреждения и ОТКАЗЫ
    //     (несовпадение сборок и т.п.), ничего не меняя;
    //  3. запись возможна ТОЛЬКО из блока подтверждения: «Применить связку» лишь
    //     раскрывает его, а POST dryRun:false отправляет кнопка «Подтвердить и
    //     применить». Один случайный клик раскладку кластера не меняет.

    // bindMasters — кто может быть мастером: роль main с учётом черновика.
    function bindMasters(st) {
        var out = [];
        (st.backends || []).forEach(function (b) {
            if (roleOfNode(st, b) === 'main') { out.push(b); }
        });
        return out;
    }

    // effectiveMasterId — мастер, с которым работает карточка.
    //
    // Явный выбор оператора главнее данных: он мог ткнуть в узел БЕЗ роли main, и
    // сервер сам поднимет его до мастера при применении (подпись «станет мастером»
    // говорит об этом прямо). Если выбора нет — берём первого мастера, иначе окно
    // открывалось бы «пустым» при уже настроенной связке.
    function effectiveMasterId(st) {
        var want = String(st.bindMasterId || '');
        if (want) { return want; }
        var masters = bindMasters(st);
        return masters.length ? masters[0].id : '';
    }

    // nodeLabel — «Имя (id)»: оператор ищет глазами по имени, а id нужен для лога.
    function nodeLabel(st, id) {
        var b = backendByID(st, String(id || ''));
        if (!b) { return String(id || ''); }
        var name = String(b.name || '');
        return name && name !== b.id ? name + ' (' + b.id + ')' : String(id || '');
    }

    // bindingOwnerOf — какому мастеру донор привязан ЯВНО ('' — никому).
    //
    // Строки, привязанные к ДРУГОМУ мастеру, не прячем: оператор должен видеть, что
    // узел занят и кем, иначе окно выглядело бы «потерявшим» донора (та же ошибка,
    // что R249 ловил в ручном редакторе наборов).
    function bindingOwnerOf(st, donorId) {
        var map = st.bindings || {};
        var masters = Object.keys(map);
        for (var i = 0; i < masters.length; i++) {
            var list = map[masters[i]] || [];
            for (var j = 0; j < list.length; j++) {
                if (list[j] === donorId) { return masters[i]; }
            }
        }
        return '';
    }

    // selectedDonorIDs — черновик выбора. Сортируем: тело запроса должно быть
    // предсказуемым (и в логе балансера, и в тестах), сервер всё равно нормализует.
    function selectedDonorIDs(st) {
        return Object.keys(st.bindSel || {}).filter(function (id) {
            return !!st.bindSel[id];
        }).sort();
    }

    // rebuildBindSel — набрать доноров из СОХРАНЁННОЙ связки выбранного мастера.
    function rebuildBindSel(st, masterId) {
        var sel = {};
        var list = (masterId && st.bindings && st.bindings[masterId]) ? st.bindings[masterId] : [];
        list.forEach(function (id) { sel[id] = true; });
        st.bindSel = sel;
        st.bindSelMaster = String(masterId || '');
    }

    // syncBindMasterR862 — привести выбор мастера и набор доноров к данным сервера.
    //
    // Набор доноров пересобирается ТОЛЬКО при смене мастера: иначе перезагрузка панели
    // (после применения ролей) стирала бы галочки, которые оператор ещё не применил.
    function syncBindMasterR862() {
        var st = state;
        var master = effectiveMasterId(st);
        if (String(st.bindMasterId || '') !== master) { st.bindMasterId = master; }
        if (String(st.bindSelMaster || '') !== master) { rebuildBindSel(st, master); }
        return master;
    }

    // bindBody — тело POST /api/v1/backends/bindings.
    //
    // Карта связок отправляется ЦЕЛИКОМ (так её ждёт сервер), поэтому в ней остаются
    // записи других мастеров: иначе применение из этого окна молча сняло бы их связки.
    function bindBody(st, dryRun) {
        var master = effectiveMasterId(st);
        var map = {};
        Object.keys(st.bindings || {}).forEach(function (m) {
            map[m] = (st.bindings[m] || []).slice();
        });
        if (master) { map[master] = selectedDonorIDs(st); }
        return { bindings: map, dryRun: !!dryRun };
    }

    // formatAt862 — RFC3339 в вид «2026-12-07 10:11:12 UTC».
    //
    // Сырой «2026-12-07T10:11:12Z» оператор читает хуже, а локаль браузера делает вид
    // невоспроизводимым (в тестах — от машины). Формат фиксирован, часовой пояс — UTC.
    function formatAt862(value) {
        var s = String(value || '');
        if (/^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}/.test(s)) {
            return s.slice(0, 19).replace('T', ' ') + ' UTC';
        }
        return s;
    }

    function nowLabel862() {
        return formatAt862(new Date().toISOString());
    }

    // warnItemsHtml — предупреждения сервера приходят в двух видах: строками (внутри
    // плана мастера) и объектами {backendId, message} (верхний уровень ответа).
    function warnItemsHtml(list) {
        return (list || []).map(function (w) {
            var text = typeof w === 'string'
                ? w
                : ((w && w.backendId ? String(w.backendId) + ': ' : '') + String((w && w.message) || ''));
            return '<li>' + escapeHtml(text) + '</li>';
        }).join('');
    }

    // bindConfirmHtml — «отбивка»: что ИМЕННО уйдёт на сервер.
    //
    // Показываем план сервера как есть, включая отказы: если хоть один узел отклонён,
    // подтверждение выключено — сервер в этом случае не применяет НИЧЕГО, и делать
    // вид, что «применится остальное», нельзя.
    function bindConfirmHtml(st) {
        if (!st.bindConfirm || !st.bindPlan) { return ''; }
        var plan = st.bindPlan || {};
        var plans = plan.plans || [];
        var changes = plan.roleChanges || [];
        var warnings = plan.warnings || [];
        var rejected = plan.rejected || [];
        var body = '';
        if (!plans.length) {
            body += '<div class="bm-hint">' + escapeHtml(T('merge.bindings.planEmpty')) + '</div>';
        }
        plans.forEach(function (item) {
            var donorNames = (item.donorIds || []).map(function (id) { return nodeLabel(st, id); }).join(', ');
            var servers = item.servers || [];
            body += '<div class="bm-bind-summary" data-plan-master="' + escapeHtml(item.masterId || '') + '">' +
                escapeHtml(T('merge.bindings.master')) + ': <strong>' +
                escapeHtml(nodeLabel(st, item.masterId)) + '</strong> → ' +
                (donorNames ? escapeHtml(donorNames) : escapeHtml(T('merge.bindings.planEmpty'))) + '</div>' +
                '<div class="bm-bind-servers">' + escapeHtml(T('merge.bindings.planServers')) + ': ' +
                (servers.length ? escapeHtml(servers.join(', ')) : escapeHtml(T('merge.bindings.planEmpty'))) + '</div>';
        });
        if (changes.length) {
            body += '<div class="bm-bind-changes"><strong>' + escapeHtml(T('merge.bindings.planRoleChanges')) +
                '</strong><ul>' + changes.map(function (c) {
                    return '<li>' + escapeHtml(T('merge.col.role')) + ' ' + escapeHtml(c.backendId || '') + ': ' +
                        escapeHtml(c.from ? c.from : '—') + ' → ' + escapeHtml(c.to || '') + '</li>';
                }).join('') + '</ul></div>';
        }
        if (warnings.length) {
            body += '<div class="bm-bind-warnings"><strong>' + escapeHtml(T('merge.bindings.planWarnings')) +
                '</strong><ul>' + warnItemsHtml(warnings) + '</ul></div>';
        }
        if (rejected.length) {
            body += '<div class="bm-bind-rejected"><strong>' + escapeHtml(T('merge.bindings.planRejected')) +
                '</strong><ul>' + rejected.map(function (r) {
                    return '<li>' + escapeHtml((r.backendId || '') + ' — ' + (r.error || '')) + '</li>';
                }).join('') + '</ul></div>';
        }
        var canConfirm = !rejected.length && !st.bindBusy;
        return '<div class="bm-bind-confirm" id="bmBindConfirm">' +
            '<strong>' + escapeHtml(T('merge.bindings.planTitle')) + '</strong>' + body +
            '<div class="bm-actions form-actions">' +
            '<button type="button" class="btn btn-primary" id="bmBindConfirmOk"' +
            (canConfirm ? '' : ' disabled') + '>' + escapeHtml(T('merge.bindings.confirm')) + '</button>' +
            '<button type="button" class="btn btn-secondary" id="bmBindCancel">' +
            escapeHtml(T('merge.bindings.cancel')) + '</button>' +
            '</div></div>';
    }

    // bindResultHtml — ЧТО ПОЛУЧИЛОСЬ: по каждому мастеру «применено/деградировало»
    // с причиной, отложенные смены ролей (узел был занят генерацией) и время.
    //
    // Отдельно от плана намеренно: план отвечает «что будет», результат — «что стало».
    // Раньше после нажатия «Применить» окно молчало, и понять, поехала раскладка или
    // нет, было негде.
    function bindResultHtml(st) {
        var res = st.bindResult;
        if (!res) { return ''; }
        var applied = res.applied || [];
        var warnings = res.warnings || [];
        var deferred = res.deferred || [];
        var degraded = applied.some(function (item) { return !!(item && item.degraded); });
        var body = '';
        applied.forEach(function (item) {
            var count = (item.servers || []).length;
            if (item.degraded) {
                body += '<li class="bm-bind-bad">' + escapeHtml(T('merge.bindings.appliedDegraded', {
                    master: nodeLabel(st, item.masterId),
                    reason: item.reason ? String(item.reason) : '—'
                })) + '</li>';
            } else {
                body += '<li class="bm-bind-good">' + escapeHtml(T('merge.bindings.appliedOk', {
                    master: nodeLabel(st, item.masterId),
                    count: String(count)
                })) + '</li>';
            }
        });
        if (!applied.length) {
            body += '<li class="bm-bind-good">' + escapeHtml(T('merge.bindings.appliedOk', {
                master: nodeLabel(st, effectiveMasterId(st)),
                count: '0'
            })) + '</li>';
        }
        if (warnings.length) {
            body += '<li><strong>' + escapeHtml(T('merge.bindings.planWarnings')) + '</strong><ul>' +
                warnItemsHtml(warnings) + '</ul></li>';
        }
        if (deferred.length) {
            body += '<li><strong>' + escapeHtml(T('merge.roles.deferred', { count: String(deferred.length) })) +
                '</strong><ul>' + deferred.map(function (d) {
                    return '<li>' + escapeHtml(T('merge.bindings.deferredItem', {
                        backend: nodeLabel(st, d && d.backendId),
                        role: String((d && d.role) || ''),
                        streams: String((d && d.activeStreams) || 0)
                    })) + '</li>';
                }).join('') + '</ul></li>';
        }
        return '<div class="bm-bind-result' + (degraded ? ' is-degraded' : '') + '" id="bmBindResult">' +
            '<strong>' + escapeHtml(T('merge.bindings.resultTitle')) + '</strong>' +
            '<div class="bm-hint" id="bmBindResultAt">' +
            escapeHtml(T('merge.bindings.statusAt', { at: String(res.at || '') })) + '</div>' +
            '<ul class="bm-bind-result-list">' + body + '</ul></div>';
    }

    // bindingsCardHtml — ГЛАВНАЯ карточка: явный выбор мастера и его доноров.
    function bindingsCardHtml(st) {
        var backends = st.backends || [];
        if (!backends.length) { return ''; }
        var masters = bindMasters(st);
        var masterId = effectiveMasterId(st);
        // Мастера нет — разрешаем выбрать ЛЮБОЙ узел и говорим об этом прямо: сервер
        // поднимет его до main при применении связки. Прятать выбор значило бы
        // заставлять оператора идти в таблицу ролей ради одного действия.
        var candidates = masters.length ? masters : backends;
        var promote = !masters.length;

        var options = '';
        var masterInList = false;
        candidates.forEach(function (b) { if (b.id === masterId) { masterInList = true; } });
        if (!masterId) {
            options += '<option value="" selected>' + escapeHtml(T('merge.bindings.masterPlaceholder')) + '</option>';
        } else if (!masterInList) {
            // Выбранный мастер сейчас не main (оператор ткнул в узел без роли или снял
            // черновик роли). Показываем его первой строкой: иначе селект молча
            // показывал бы ЧУЖОЙ узел, а применялась бы связка для выбранного.
            options += '<option value="' + escapeHtml(masterId) + '" selected>' +
                escapeHtml(nodeLabel(st, masterId) + ' (' + T('merge.bindings.promote') + ')') + '</option>';
        }
        options += candidates.map(function (b) {
            var label = String(b.name || b.id);
            if (promote) { label += ' (' + T('merge.bindings.promote') + ')'; }
            return '<option value="' + escapeHtml(b.id) + '"' + (b.id === masterId ? ' selected' : '') + '>' +
                escapeHtml(label) + '</option>';
        }).join('');

        var rows = '';
        backends.forEach(function (b) {
            if (b.id === masterId) { return; }
            var owner = bindingOwnerOf(st, b.id);
            var foreign = !!owner && owner !== masterId;
            var checked = !foreign && !!(st.bindSel && st.bindSel[b.id]);
            var ownerHtml;
            if (!owner) {
                ownerHtml = '<span class="bm-chip is-muted">' + escapeHtml(T('merge.bindings.free')) + '</span>';
            } else if (foreign) {
                ownerHtml = escapeHtml(T('merge.bindings.boundToOther', { master: nodeLabel(st, owner) }));
            } else {
                ownerHtml = '<span class="bm-chip is-ok">' + escapeHtml(nodeLabel(st, owner)) + '</span>';
            }
            rows += '<tr data-bind-row="' + escapeHtml(b.id) + '"' + (foreign ? ' class="bm-row-off"' : '') + '>' +
                '<td class="bm-col-pick"><input type="checkbox" data-bind-donor="' + escapeHtml(b.id) + '"' +
                (checked ? ' checked' : '') + (foreign ? ' disabled' : '') + '></td>' +
                '<td>' + escapeHtml(b.name || b.id) + '</td>' +
                '<td>' + escapeHtml(b.host || '') + '</td>' +
                '<td>' + statusChipOf(b) + '</td>' +
                '<td>' + rpcChipsOf(b) + '</td>' +
                '<td>' + escapeHtml(b.llamaBuild || '—') + '</td>' +
                '<td>' + ownerHtml + '</td>' +
                '</tr>';
        });

        // Применить состав можно только по СВЕЖЕМУ плану: правка галочек после
        // проверки делает план недействительным (он описывает уже другой состав).
        var canApply = !!(st.bindPlan && !st.bindPlanDirty && !st.bindBusy);
        var statusAt = st.bindStatusAt
            ? '<div class="bm-hint" id="bmBindStatusAt">' +
              escapeHtml(T('merge.bindings.statusAt', { at: String(st.bindStatusAt) })) + '</div>'
            : '';
        var hint = st.bindHint
            ? '<div class="bm-hint bm-action-hint" id="bmBindHint">' + escapeHtml(st.bindHint) + '</div>'
            : '';
        var error = st.bindError
            ? '<div class="bm-error" id="bmBindError">' + escapeHtml(st.bindError) + '</div>'
            : '';
        var stale = (st.bindPlan && st.bindPlanDirty && !st.bindBusy)
            ? '<div class="bm-warn" id="bmBindStale">' + escapeHtml(T('merge.bindings.stale')) + '</div>'
            : '';
        return '<div class="bm-bindings" id="bmBindingsCard">' +
            '<strong>' + escapeHtml(T('merge.bindings.title')) + '</strong>' +
            '<div class="bm-hint">' + escapeHtml(T('merge.bindings.hint')) + '</div>' +
            (masters.length ? '' : '<div class="bm-hint" id="bmBindNoMaster">' +
                escapeHtml(T('merge.bindings.noMaster')) + '</div>') +
            '<div class="bm-field bm-bind-master form-group">' +
            '<label class="bm-field-label" for="bmBindMaster">' + escapeHtml(T('merge.bindings.master')) + '</label>' +
            '<select class="form-control" id="bmBindMaster">' + options + '</select>' +
            '</div>' +
            '<div class="bm-table-scroll">' +
            '<table class="gguf-mp-table bm-bind-table"><thead><tr>' +
            '<th class="bm-col-pick">' + escapeHtml(T('merge.bindings.col.pick')) + '</th>' +
            '<th>' + escapeHtml(T('merge.col.node')) + '</th>' +
            '<th>' + escapeHtml(T('merge.col.host')) + '</th>' +
            '<th>' + escapeHtml(T('merge.nodes.col.state')) + '</th>' +
            '<th>' + escapeHtml(T('merge.nodes.col.rpc')) + '</th>' +
            '<th>' + escapeHtml(T('merge.nodes.col.build')) + '</th>' +
            '<th>' + escapeHtml(T('merge.bindings.col.boundTo')) + '</th>' +
            '</tr></thead><tbody>' + rows + '</tbody></table></div>' +
            statusAt +
            '<div class="bm-actions form-actions">' +
            '<button type="button" class="btn btn-secondary" id="bmBindCheck"' +
            (st.bindBusy ? ' disabled' : '') + '>' + escapeHtml(T('merge.bindings.check')) + '</button>' +
            '<button type="button" class="btn btn-primary" id="bmBindApply"' +
            (canApply ? '' : ' disabled') + '>' + escapeHtml(T('merge.bindings.apply')) + '</button>' +
            '</div>' + hint + error + stale + bindConfirmHtml(st) + bindResultHtml(st) + '</div>';
    }

    // markBindPlanStaleR862 — набор изменили после проверки: план относится к старым
    // галочкам. Подтверждение закрываем (подтверждать нечего), план оставляем —
    // оператор видит «план устарел», а не пустоту.
    function markBindPlanStaleR862() {
        if (state.bindPlan) {
            state.bindPlanDirty = true;
            state.bindConfirm = false;
        }
        state.bindError = '';
        state.bindHint = '';
    }

    // loadBindingsR862 — GET связок и статусов узлов.
    //
    // Ошибку НЕ пробрасываем: карточка связок обязана открываться и на сборке без этой
    // ручки (тот же приём, что у раскладки в R249) — просто покажет пустое состояние.
    function loadBindingsR862() {
        return getJSON('/api/v1/backends/bindings').then(function (resp) {
            state.bindings = (resp && resp.bindings) || {};
            state.bindStatusAt = formatAt862(resp && resp.generatedAt);
            syncBindMasterR862();
            return resp || null;
        }).catch(function () {
            state.bindings = state.bindings || {};
            return null;
        });
    }

    // checkBindingsR862 — «Проверить статус и план»: POST dryRun:true, ничего не меняет.
    function checkBindingsR862() {
        var st = state;
        if (!effectiveMasterId(st)) {
            st.bindError = T('merge.bindings.nothingToApply');
            st.bindConfirm = false;
            render();
            return Promise.resolve(null);
        }
        st.bindBusy = true;
        st.bindError = '';
        st.bindHint = T('merge.bindings.checking');
        st.bindPlan = null;
        st.bindPlanDirty = false;
        st.bindConfirm = false;
        render();
        return postJSON('/api/v1/backends/bindings', bindBody(st, true)).then(function (resp) {
            st.bindBusy = false;
            st.bindHint = '';
            st.bindPlan = resp || null;
            st.bindPlanDirty = false;
            // Отчёт dryRun — это и есть «отбивка»: показываем его сразу и ждём
            // отдельного подтверждения. Отказ (rejected) тоже показываем здесь же.
            st.bindConfirm = !!(resp && (resp.status === 'dry_run' || resp.status === 'rejected'));
            st.bindStatusAt = nowLabel862();
            render();
            return st.bindPlan;
        }).catch(function (err) {
            st.bindBusy = false;
            st.bindHint = '';
            // Отказ уже нарисован в панели, поэтому пробрасывать его нельзя: иначе
            // получилось бы необработанное отклонение промиса.
            st.bindError = T('merge.bindings.checkFailed') + ': ' + ((err && err.message) || String(err));
            render();
            return null;
        });
    }

    // openBindConfirmR862 — показать блок подтверждения (сеть не трогаем).
    function openBindConfirmR862() {
        var st = state;
        st.bindError = '';
        if (!st.bindPlan) {
            st.bindError = T('merge.bindings.nothingToApply');
            render();
            return Promise.resolve(null);
        }
        if (st.bindPlanDirty) {
            st.bindError = T('merge.bindings.stale');
            render();
            return Promise.resolve(null);
        }
        st.bindConfirm = true;
        render();
        return Promise.resolve(null);
    }

    function cancelBindingsR862() {
        var st = state;
        st.bindConfirm = false;
        st.bindPlan = null;
        st.bindPlanDirty = false;
        st.bindError = '';
        st.bindHint = '';
        render();
        return Promise.resolve(null);
    }

    // applyBindingsR862 — ЗАПИСЬ связки (POST dryRun:false).
    //
    // Вызывается ТОЛЬКО кнопкой подтверждения. Проверяем ровно три условия: план есть,
    // он свежий, отказов нет. В любом другом случае пишем причину текстом и уходим.
    function applyBindingsR862() {
        var st = state;
        if (!st.bindConfirm) {
            // Первый клик «Применить связку» ничего не пишет: он раскрывает отбивку.
            return openBindConfirmR862();
        }
        if (!st.bindPlan || st.bindPlanDirty) {
            st.bindError = T('merge.bindings.stale');
            st.bindConfirm = false;
            render();
            return Promise.resolve(null);
        }
        var rejected = st.bindPlan.rejected || [];
        if (rejected.length) {
            st.bindError = T('merge.bindings.planRejected') + ': ' + rejected.map(function (r) {
                return (r.backendId || '') + ' — ' + (r.error || '');
            }).join('; ');
            st.bindConfirm = false;
            render();
            return Promise.resolve(null);
        }
        st.bindBusy = true;
        st.bindError = '';
        st.bindHint = T('merge.bindings.applying');
        render();
        return postJSON('/api/v1/backends/bindings', bindBody(st, false)).then(function (resp) {
            st.bindBusy = false;
            st.bindHint = '';
            st.bindResult = resp || null;
            if (st.bindResult) { st.bindResult.at = nowLabel862(); }
            if (resp && resp.bindings) { st.bindings = resp.bindings; }
            st.bindConfirm = false;
            st.bindPlan = null;
            st.bindPlanDirty = false;
            st.bindStatusAt = nowLabel862();
            rebuildBindSel(st, effectiveMasterId(st));
            render();
            // Состав и роли изменились на сервере — перечитываем узлы, но результат
            // применения из панели НЕ убираем: оператор должен его увидеть.
            return loadBackends().then(function () {
                render();
                return st.bindResult;
            }, function () {
                render();
                return st.bindResult;
            });
        }).catch(function (err) {
            st.bindBusy = false;
            st.bindHint = '';
            st.bindError = T('merge.bindings.applyFailed') + ': ' + ((err && err.message) || String(err));
            render();
            return null;
        });
    }

    function panelHtml(st) {
        return '' +
            // R181: своего заголовка НЕ рисуем - он уже в шапке карточки;
            // дубль «Объединение бэкендов» дважды подряд выглядел ошибкой вёрстки.
            '<div class="bm-header">' +
            '<div class="bm-hint">' + escapeHtml(T('merge.hint')) + '</div></div>' +
            // R862: порядок карточек повторяет порядок работы оператора.
            // 1) статус узлов и роли; 2) ЯВНАЯ связка мастер → доноры (главный путь);
            // 3) ручной редактор группы, свёрнутый: он нужен редко и раньше путал,
            //    потому что стоял на виду вместе с ролями (жалоба «запутано
            //    разложение»).
            nodesCardHtml(st) +
            bindingsCardHtml(st) +
            '<details class="bm-advanced" id="bmAdvanced">' +
            '<summary>' + escapeHtml(T('merge.bindings.advancedTitle')) + '</summary>' +
            '<div class="bm-hint">' + escapeHtml(T('merge.bindings.advancedHint')) + '</div>' +
            '<div class="bm-field bm-model-field form-group">' +
            '<label class="bm-field-label" for="bmModel">' + escapeHtml(T('merge.model')) + '</label>' +
            '<input type="text" class="form-control" id="bmModel" list="bmModelList" autocomplete="off" ' +
            'placeholder="' + escapeHtml(T('merge.modelPlaceholder')) + '" ' +
            'value="' + escapeHtml(st.model) + '">' +
            '<datalist id="bmModelList">' + modelOptionsHtml(st) + '</datalist>' +
            modelCoverageHtml(st) +
            '</div>' +
            '<div class="bm-field bm-link form-group"><label class="bm-field-label" for="bmLinkMbps">' + escapeHtml(T('merge.link')) +
            '<span class="bm-hint-inline">' + escapeHtml(T('merge.linkHint')) + '</span></label>' +
            '<div class="bm-link-row">' +
            '<input type="number" class="form-control" id="bmLinkMbps" min="0" step="100" value="' +
            (st.bandwidthMbps > 0 ? st.bandwidthMbps : '') + '" placeholder="' + escapeHtml(T('merge.linkAuto')) + '">' +
            '<span class="bm-link-unit">' + escapeHtml(T('merge.mbps')) + '</span>' +
            '<button type="button" class="btn btn-secondary" id="bmMeasure"' + (st.busy ? ' disabled' : '') + '>' + escapeHtml(T('merge.measure')) + '</button>' +
            '</div>' +
            (st.linkHint ? '<div class="bm-hint">' + escapeHtml(st.linkHint) + '</div>' : '') +
            '</div>' +
            '<div class="bm-field bm-strategy-field form-group">' +
            '<label class="bm-field-label" for="bmStrategy">' + escapeHtml(T('merge.strategy')) + '</label>' +
            '<select class="form-control" id="bmStrategy">' +
            '<option value="layer"' + (st.strategy === 'layer' ? ' selected' : '') + '>' + escapeHtml(T('merge.strategy.layer')) + '</option>' +
            '<option value="row"' + (st.strategy === 'row' ? ' selected' : '') + '>' + escapeHtml(T('merge.strategy.row')) + '</option>' +
            '</select></div>' +
            '<div class="bm-list">' + backendsHtml(st) + '</div>' +
            actionHintHtml(st) +
            '<div class="bm-actions form-actions">' +
            '<button type="button" class="btn btn-secondary" id="bmCheck"' + (st.busy ? ' disabled' : '') + '>' + escapeHtml(T('merge.check')) + '</button>' +
            '<button type="button" class="btn btn-primary" id="bmApply"' + (st.busy ? ' disabled' : '') + '>' + escapeHtml(T('merge.apply')) + '</button>' +
            '</div>' +
            '<div class="bm-groups">' + groupsHtml(st) + '</div>' +
            '</details>' +
            resultHtml(st);
    }

    function groupsHtml(st) {
        var groups = (st.result && st.result.groups) ? st.result.groups : [];
        if (!groups.length) { return ''; }
        return '<strong>' + escapeHtml(T('merge.groups')) + '</strong><ul>' + groups.map(function (g) {
            return '<li>' + escapeHtml(g.id) + ' — ' + escapeHtml(g.strategy || '') +
                ' (' + escapeHtml(T('merge.ready')) + ': ' + escapeHtml(g.usable ? T('common.yes') : T('common.no')) + ')' +
                ' <button type="button" id="bmSplit" data-group="' + escapeHtml(g.id) + '">' +
                escapeHtml(T('merge.split')) + '</button></li>';
        }).join('') + '</ul>';
    }

    // --- действия ---------------------------------------------------------

    function render(rootId) {
        if (!globalThis.document || !globalThis.document.getElementById) { return false; }
        var root = globalThis.document.getElementById(rootId || MOUNT_ID);
        if (!root) { return false; }
        root.innerHTML = panelHtml(state);
        return true;
    }

    function mount(rootId) {
        loadLinkSetting(state);
        state.lang = (globalThis.I18N && globalThis.I18N.getLang) ? globalThis.I18N.getLang() : state.lang;
        return loadBackends().then(function () {
            return render(rootId);
        }).catch(function (err) {
            state.errorKey = 'merge.backendsFailed';
            render(rootId);
            throw err;
        });
    }

    // modelsOfBackend — имена моделей узла из разных источников.
    //
    // /api/v1/backends отдаёт конфигурацию и статусы, но не список моделей;
    // модели лежат в cluster state (его держит app.js): llama_cpp - в
    // llamaCpp.loadedModels, Ollama - в ollama.backendCapacity.availableModels.
    // Читаем через window.App.context.data, чтобы панель не делала лишних
    // запросов и показывала то же, что страница «Модели».
    function modelsOfBackend(backend) {
        var out = [];
        function add(name) {
            var n = String(name || '').trim();
            if (n && out.indexOf(n) < 0) { out.push(n); }
        }
        if (backend && Array.isArray(backend.models)) {
            backend.models.forEach(add);
        }
        var cpp = backend && backend.llamaCpp && Array.isArray(backend.llamaCpp.loadedModels)
            ? backend.llamaCpp.loadedModels : [];
        cpp.forEach(function (m) { if (m && m.name) { add(m.name); } });
        // AvailableModels - GGUF-инвентарь узла (cppworker /api/models), а не
        // только загруженное сейчас: для объединения нужна именно модель, которая
        // есть на узлах, а загружать её будет мастер после применения.
        var cppAvailable = backend && backend.llamaCpp && Array.isArray(backend.llamaCpp.availableModels)
            ? backend.llamaCpp.availableModels : [];
        cppAvailable.forEach(function (m) { if (m && m.name) { add(m.name); } });
        var ollama = backend && backend.ollama && backend.ollama.backendCapacity
            && Array.isArray(backend.ollama.backendCapacity.availableModels)
            ? backend.ollama.backendCapacity.availableModels : [];
        ollama.forEach(function (m) { if (m && m.name) { add(m.name); } });
        return out;
    }

    function clusterBackends() {
        try {
            var data = globalThis.App && globalThis.App.context && globalThis.App.context.data;
            return (data && Array.isArray(data.backends)) ? data.backends : [];
        } catch (e) {
            return [];
        }
    }

    function clusterBackendByID(id) {
        var list = clusterBackends();
        for (var i = 0; i < list.length; i++) {
            if (list[i] && list[i].id === id) { return list[i]; }
        }
        return null;
    }

    function addModelName(backend, name) {
        var n = String(name || '').trim();
        if (!n || !backend) { return; }
        if (!Array.isArray(backend.models)) { backend.models = []; }
        if (backend.models.indexOf(n) < 0) { backend.models.push(n); }
    }

    // enrichModels — догрузить инвентарь моделей по узлам.
    //
    // ВАЖНО: не блокирует первую отрисовку. Живой случай: cppworker одного из
    // узлов не отвечает, /api/v1/backends/{id}/models висит, и Promise.all
    // оставлял панель ПУСТОЙ (рендер ждал мёртвый узел). Теперь панель рисуется
    // сразу, а список моделей дополняется, когда узлы ответили (или отвалились
    // по таймауту).
    var MODEL_TIMEOUT_MS = 5000;

    function withTimeout(promise, ms) {
        return new Promise(function (resolve, reject) {
            var timer = setTimeout(function () { reject(new Error('timeout')); }, ms);
            promise.then(function (v) { clearTimeout(timer); resolve(v); },
                function (e) { clearTimeout(timer); reject(e); });
        });
    }

    // refreshModelOptionsUI — точечное обновление вариантов и подсказки.
    // Полная перерисовка сбросила бы фокус, если оператор уже начал вводить имя.
    function refreshModelOptionsUI() {
        var doc = globalThis.document;
        if (!doc || !doc.getElementById) { return; }
        var dl = doc.getElementById('bmModelList');
        if (dl) { dl.innerHTML = modelOptionsHtml(state); }
        updateModelHint();
    }

    function enrichModels() {
        var jobs = state.backends.map(function (b) {
            return withTimeout(
                getJSON('/api/v1/backends/' + encodeURIComponent(b.id) + '/models'),
                MODEL_TIMEOUT_MS
            ).then(function (res) {
                var models = (res && (res.models || res.data)) || [];
                models.forEach(function (m) { addModelName(b, m && (m.name || m.model)); });
                // Каждый ответ обновляет список сразу: один медленный узел не
                // должен задерживать варианты моделей с уже ответивших.
                refreshModelOptionsUI();
            }).catch(function () { /* узел не ответил - подсказка неполная, но панель жива */ });
        });
        return Promise.all(jobs).then(refreshModelOptionsUI);
    }

    function loadBackends() {
        // R249 (2026-10-28): тянем и текущую раскладку. Без неё таблица не знала,
        // какие узлы уже заняты ДРУГОЙ группой, и оператор мог добавить того же
        // донора второму мастеру — сервер это отвергал, но уже на «Применить».
        // Ошибку получения раскладки намеренно глотаем: фильтрация — удобство,
        // панель обязана открываться и без неё.
        var placementPromise = getJSON('/api/v1/placement').then(function (resp) {
            state.current = resp || null;
            return resp;
        }).catch(function () {
            state.current = null;
            return null;
        });
        // R862: тот же приём для связок мастер↔донор. Из этого ответа берём и статус
        // КАЖДОГО узла (rpcNode/llamaBuild/boundTo) — без него таблицы не могут
        // ответить на вопрос «поедет ли раскладка на этом доноре».
        var bindingsPromise = loadBindingsR862();
        return Promise.all([getJSON('/api/v1/backends'), placementPromise, bindingsPromise]).then(function (results) {
            var resp = results[0];
            var bindState = results[2];
            var nodeInfo = {};
            ((bindState && bindState.nodes) || []).forEach(function (n) {
                if (n && n.id) { nodeInfo[n.id] = n; }
            });
            var list = (resp && resp.backends) || [];
            state.backends = list.filter(function (b) {
                return b && b.type === 'image_cpp' ? false : (b.type === 'llama_cpp' || b.type === '');
            }).map(function (b) {
                var fromCluster = clusterBackendByID(b.id);
                var node = nodeInfo[b.id] || null;
                return {
                    id: b.id,
                    // R862: имя нужно таблицам (оператор ищет узел глазами по имени,
                    // а не по id из конфига); берём из связок, если /backends не отдал.
                    name: String(b.name || (node && node.name) || ''),
                    host: b.host,
                    type: b.type,
                    status: b.status || (node && node.status) || '',
                    // R770: текущая роль узла. Раньше она не переносилась в состояние
                    // панели, и таблица ролей показывала «авто» у всех узлов — теперь
                    // селект показывает то, что на сервере.
                    role: String(b.role || (node && node.role) || ''),
                    // R250 (2026-10-28): «не использовать бэкенд» — состояние
                    // тумблера. Читаем из /api/v1/backends: сервер обязан отдавать
                    // флаг в списке, иначе панель показывала бы выключенный узел
                    // рабочим (и повторное нажатие «включить» было бы вслепую).
                    disabled: !!b.disabled,
                    disabledReason: String(b.disabledReason || ''),
                    // R862: статус RPC-узла, сборка и явная привязка к мастеру.
                    rpcNode: (node && node.rpcNode) || null,
                    llamaBuild: String((node && node.llamaBuild) || b.llamaBuild || ''),
                    boundTo: String((node && node.boundTo) || ''),
                    // R240: имена моделей для подсказки в поле «Модель».
                    models: modelsOfBackend(fromCluster || b)
                };
            });
            // Выбор мастера и набор доноров выправляем ПОСЛЕ узлов: иначе связка
            // ссылалась бы на роли из предыдущей загрузки.
            syncBindMasterR862();
            // Инвентарь узла: GET /api/v1/backends/{id}/models отдаёт модели,
            // которые лежат на диске (включая незагруженные). Именно они нужны
            // для объединения; cluster state знает только загруженное сейчас.
            state.modelsReady = enrichModels();
            return state.backends;
        });
    }

    // --- канал между узлами (R166, 2026-10-17) ---------------------------
    //
    // ЗАЧЕМ ЯВНОЕ ПОЛЕ. Пропускная способность канала — ключевой параметр раскладки:
    // по ней оценивается трафик (composition.EstimateTraffic) и решается, тянет ли
    // layer-split по сети. До R166 число бралось только из .env (LB_RPC_LINK_MBPS) и
    // молча устаревало; теперь балансер САМ замеряет канал до узлов при старте
    // (и далее раз в период), а здесь оператор может перезамерить и/или задать
    // значение руками — с явным указанием, чей это замер.
    var LINK_STORAGE_KEY = 'ollamalegion_link_mbps';

    function loadLinkSetting(st) {
        try {
            var v = globalThis.localStorage.getItem(LINK_STORAGE_KEY);
            var n = v ? parseInt(v, 10) : 0;
            if (n > 0) { st.bandwidthMbps = n; }
        } catch (e) { /* localStorage недоступен — работаем как «авто» */ }
    }

    function saveLinkSetting(mbps) {
        try {
            if (mbps > 0) { globalThis.localStorage.setItem(LINK_STORAGE_KEY, String(mbps)); }
            else { globalThis.localStorage.removeItem(LINK_STORAGE_KEY); }
        } catch (e) { /* noop */ }
    }

    // linkHint — человекочитаемое «что пойдёт в оценку» (из ответа балансера).
    function linkHintFrom(bw) {
        if (!bw) { return ''; }
        var src = bw.source || '';
        var mbps = bw.mbps_bits || 0;
        var mBps = bw.mbps || 0;
        if (!mbps && !mBps) { return ''; }
        return T('merge.linkApplied') + ': ' + mbps + ' ' + T('merge.mbps') +
            ' (' + Math.round(mBps) + ' ' + T('merge.mBps') + '), ' + T('merge.source') + ': ' +
            (src === 'auto' ? T('merge.source.auto') : src === 'request' ? T('merge.source.request')
                : src === 'env' ? T('merge.source.env') : T('merge.source.default'));
    }

    function planBody(st) {
        return {
            models: [{ name: st.model, sizeBytes: st.sizeBytes || 0, hiddenSize: st.hiddenSize || 0, layers: st.layers || 0, nCtx: st.nCtx || 0 }],
            lang: st.lang,
            tokensPerSecond: st.tokensPerSecond || DEFAULT_TPS,
            // R166: 0 = «пусть балансер решит сам» (автозамер/env/дефолт).
            bandwidthMBps: st.bandwidthMbps > 0 ? Math.round(st.bandwidthMbps / 8) : 0
        };
    }

    function validateBody(st, group) {
        return {
            group: group,
            model: {
                name: st.model,
                backendType: 'llama_cpp',
                sizeBytes: st.sizeBytes || 0,
                hiddenSize: st.hiddenSize || 0,
                layers: st.layers || 0,
                nCtx: st.nCtx || 0
            },
            lang: st.lang,
            bandwidthMBps: st.bandwidthMbps > 0 ? Math.round(st.bandwidthMbps / 8) : 0
        };
    }

    // measureLink — «Замерить»: просим балансер замерить канал до узлов сейчас.
    //
    // Почему это делает балансер, а не браузер: слои передаёт cppworker, то есть
    // путь «контейнер ↔ контейнер». Замер из браузера показал бы путь до WebUI
    // (nginx) и к делу не относится.
    function measureLink() {
        state.busy = true;
        state.linkHint = T('merge.measuring');
        render();
        return postJSON('/api/v1/rpc/link/measure', {}).then(function (res) {
            state.busy = false;
            var rows = (res && res.results) || [];
            var eff = (res && res.effective) || null;
            var parts = rows.map(function (r) {
                if (r.error) { return (r.backendId || '?') + ': ' + T('merge.linkFailed'); }
                return (r.backendId || '?') + ': ' + r.mbps + ' ' + T('merge.mbps');
            });
            state.linkHint = (parts.length ? parts.join(' · ') + ' | ' : '') + linkHintFrom(eff);
            // Поле оператора НЕ заполняем автоматически: пустое поле означает «авто»,
            // и затирать этот выбор замером — значит прятать, откуда число.
            render();
            return res;
        }).catch(function (err) {
            state.busy = false;
            state.linkHint = T('merge.linkMeasureFailed');
            render();
            throw err;
        });
    }

    // check — сухой прогон: числа плана + замечания §7. Ничего не сохраняет.
    function check() {
        var group = buildGroup(state);
        state.result = null;
        if (!group) {
            state.errorKey = selectedIDs(state).length < 2 ? 'merge.selectTwo' : 'merge.needModel';
            render();
            return Promise.resolve(null);
        }
        state.errorKey = '';
        state.busy = true;
        render();
        return Promise.all([
            postJSON('/api/v1/placement/plan', planBody(state)),
            postJSON('/api/v1/placement/validate', validateBody(state, group))
        ]).then(function (out) {
            state.plan = out[0];
            state.report = out[1];
            // R166: показываем, какая скорость канала реально ушла в оценку.
            var bw = (out[0] && out[0].bandwidth) || (out[1] && out[1].bandwidth) || null;
            if (bw) { state.linkHint = linkHintFrom(bw); }
            state.busy = false;
            render();
            return { plan: state.plan, report: state.report };
        }).catch(function (err) {
            state.busy = false;
            state.errorKey = 'merge.checkFailed';
            render();
            throw err;
        });
    }

    // apply — запись политики (PUT): полная замена секций, но чужие правила и
    // группы переносятся из текущего состояния как есть.
    function apply() {
        var group = buildGroup(state);
        if (!group) {
            state.errorKey = selectedIDs(state).length < 2 ? 'merge.selectTwo' : 'merge.needModel';
            render();
            return Promise.resolve(null);
        }
        state.errorKey = '';
        state.busy = true;
        render();
        return getJSON('/api/v1/placement').then(function (current) {
            var payload = buildApplyPayload(state, current);
            if (!payload) { throw new Error('payload'); }
            return putJSON('/api/v1/placement', {
                placement: payload.placement,
                backendGroups: payload.backendGroups
            });
        }).then(function (res) {
            state.result = res;
            state.busy = false;
            render();
            return res;
        }).catch(function (err) {
            state.busy = false;
            state.errorKey = 'merge.applyFailed';
            if (err && err.body && err.body.warnings) { state.report = { issues: warningsAsIssues(err.body.warnings) }; }
            render();
            throw err;
        });
    }

    function warningsAsIssues(warnings) {
        return (warnings || []).map(function (text) {
            return { check: 'config', level: 'error', text: text };
        });
    }

    // loadedModelsFor — что БУДЕТ ВЫГРУЖЕНО при разъединении этой группы.
    //
    // Источник — состояние групп (`groups[]` из GET /api/v1/placement), а не
    // конфиг: конфиг описывает раскладку, а загруженное знает только балансер.
    // Если объединённого списка нет, собираем из узлов — так список не потеряется
    // на сборке, которая отдаёт только per-member данные.
    function loadedModelsFor(current, groupId) {
        var groups = (current && current.groups) ? current.groups : [];
        for (var i = 0; i < groups.length; i++) {
            if (groups[i] && groups[i].id === groupId) {
                if (groups[i].loadedModels && groups[i].loadedModels.length) {
                    return groups[i].loadedModels.slice();
                }
                var fromMembers = [];
                (groups[i].members || []).forEach(function (m) {
                    (m.loadedModels || []).forEach(function (model) {
                        if (fromMembers.indexOf(model) < 0) { fromMembers.push(model); }
                    });
                });
                return fromMembers.sort();
            }
        }
        return [];
    }

    // splitConfirmMessage — текст подтверждения с тем, ЧТО потеряет оператор.
    function splitConfirmMessage(current, groupId) {
        var loaded = loadedModelsFor(current, groupId);
        var message = T('merge.splitConfirm');
        if (loaded.length) {
            message += '\n\n' + T('merge.splitWillUnload') + ': ' + loaded.join(', ');
        } else {
            message += '\n\n' + T('merge.splitNothingLoaded');
        }
        return message;
    }

    // split — «Разъединить»: снять группу и правила её модели.
    //
    // Порядок важен: сначала ЧИТАЕМ состояние (нужно и для payload, и для списка
    // выгрузки), показываем оператору, что именно потеряется, и только потом
    // записываем. Раньше подтверждение было вслепую: «снять группу?» без ответа на
    // вопрос «а что с загруженными моделями».
    function split(groupId) {
        state.busy = true;
        render();
        return getJSON('/api/v1/placement').then(function (current) {
            var payload = buildSplitPayload(current, groupId);
            if (!payload) { throw new Error('group not found: ' + groupId); }
            if (globalThis.confirm && !globalThis.confirm(splitConfirmMessage(current, groupId))) {
                state.busy = false;
                render();
                return null;
            }
            state.splitInfo = { removedRules: payload.removedRules };
            return putJSON('/api/v1/placement', {
                placement: payload.placement,
                backendGroups: payload.backendGroups
            });
        }).then(function (res) {
            state.busy = false;
            if (res === null) { return null; }
            state.result = res;
            render();
            return res;
        }).catch(function (err) {
            state.busy = false;
            state.errorKey = 'merge.splitFailed';
            render();
            throw err;
        });
    }

    // --- обработчики (проверяются тестом с поддельным событием) ------------

    function handleInput(ev) {
        var t = ev && ev.target;
        if (!t) { return; }
        if (t.id === 'bmModel') {
            state.model = String(t.value || '').trim();
            // Подсказку обновляем точечно: полная перерисовка потеряла бы фокус
            // и позицию каретки прямо во время ввода.
            updateModelHint();
            return;
        }
        if (t.id === 'bmStrategy') { state.strategy = String(t.value || 'layer'); return; }
        // R862: смена мастера в карточке связок. Набор доноров набирается заново из
        // СОХРАНЁННОЙ связки нового мастера, а прежний план помечается устаревшим:
        // подтверждать состав другого мастера было бы ошибкой.
        if (t.id === 'bmBindMaster') {
            state.bindMasterId = String(t.value || '');
            rebuildBindSel(state, state.bindMasterId);
            // План относился к ДРУГОМУ мастеру: помечаем его устаревшим (оператор видит
            // подсказку «проверьте заново»), а не делаем вид, что он актуален.
            markBindPlanStaleR862();
            render();
            return;
        }
        if (t.id === 'bmLinkMbps') {
            // R166: явный override канала. Пустое = «авто» (автозамер балансера).
            var mbps = parseInt(t.value, 10);
            if (isNaN(mbps) || mbps < 0) { mbps = 0; }
            state.bandwidthMbps = mbps;
            saveLinkSetting(mbps);
            state.linkHint = mbps > 0 ? T('merge.linkManualHint') : T('merge.linkAutoHint');
            return;
        }
        var backendId = t.getAttribute ? t.getAttribute('data-backend') : t.dataset && t.dataset.backend;
        // R770: выбор роли в таблице «Роли бэкендов» только ЗАПОМИНАЕТСЯ —
        // на сервер уходит по кнопке «Применить» (одна осознанная операция).
        //
        // Ветка по id, а не по data-атрибуту: у заглушек элементов в тестах
        // getAttribute игнорирует имя и возвращает значение первого атрибута,
        // поэтому любая ветка вида getAttribute('data-...') перехватывала бы
        // чужие события (задетыми оказывались выбор узла и радио «мастер»).
        var roleSelectPrefix = 'bmRoleSelect-';
        if (t.id && String(t.id).indexOf(roleSelectPrefix) === 0) {
            state.roleDraft[String(t.id).slice(roleSelectPrefix.length)] = String(t.value || '');
            // R862: черновик роли может поменять СПИСОК МАСТЕРОВ в карточке связок
            // (роль main — единственный кандидат). Приводим выбор мастера к нему,
            // иначе селект мастера показывал бы узел, которого в списке уже нет.
            syncBindMasterR862();
            render();
            return;
        }
        if (t.id === 'bmBackend' && backendId) {
            state.selected[backendId] = !!t.checked;
            if (!state.selected[backendId] && state.masterId === backendId) { state.masterId = ''; }
            updateModelHint();
            return;
        }
        if (t.id === 'bmMaster' && backendId) {
            state.masterId = backendId;
            state.selected[backendId] = true;
            updateModelHint();
            return;
        }
        // R249 (2026-10-28): смена РОЛИ узла (главный / донор / самодостаточный).
        //
        // Серверный API был готов давно (POST /api/v1/backends/{id}/role, персист
        // в backend-roles.json), но в UI контрола не существовало — оператор не
        // мог «поставить галочку донор» и думал, что флаг из env перестал
        // работать. Роль не блокирует панель: ответ приходит быстро (узел
        // поднимается в фоне), а причину/состояние показываем оператору.
        if (t.id === 'bmRole' && backendId) {
            setBackendRole(backendId, String(t.value || ''));
            return;
        }
        // R250 (2026-10-28): «не использовать бэкенд» — тумблер в таблице узлов.
        // Флаг проверяет СЕЛЕКТОР балансера, поэтому уже идущие запросы не рвутся:
        // узел доигрывает их и перестаёт получать новые. Именно это оператор и
        // просил вместо `docker stop` (узел пропадал из панели) и снятия роли.
        if (t.id === 'bmDisabled' && backendId) {
            setBackendDisabled(backendId, !!t.checked);
            return;
        }
        // R862: донор в карточке связок. Ветка СТРОГО последняя и только для элемента
        // БЕЗ id: у заглушек элементов в тестах getAttribute(имя) отдаёт первый
        // атрибут независимо от имени, и ветка по data-атрибуту выше перехватила бы
        // выбор узла/мастера/роли (тот же урок, что и в R770).
        var donorId = t.getAttribute
            ? t.getAttribute('data-bind-donor')
            : (t.dataset && t.dataset.bindDonor);
        if (donorId && !t.id) {
            if (t.checked) { state.bindSel[String(donorId)] = true; }
            else { delete state.bindSel[String(donorId)]; }
            markBindPlanStaleR862();
            render();
        }
    }

    // setBackendDisabled — R250: POST /api/v1/backends/{id}/enabled.
    //
    // Ответ приходит сразу (на сервере нет вызовов к узлу), и в нём есть
    // loadedModels: если на узле сейчас работает модель, она ОСТАНЕТСЯ
    // загруженной. Молчать об этом нельзя — «выключил, а GPU занята» выглядит
    // поломкой, хотя это ожидаемое поведение.
    function setBackendDisabled(backendId, disabled) {
        state.flagBusy = backendId;
        state.flagHint = '';
        state.errorKey = '';
        render();
        return postJSON('/api/v1/backends/' + encodeURIComponent(backendId) + '/enabled', {
            enabled: !disabled,
            // Причина нужна для аудита в записи бэкенда: через неделю оператор
            // должен видеть, почему узел был исключён, а не пустой флажок.
            reason: disabled ? T('merge.useReasonDefault') : ''
        }).then(function (resp) {
            state.flagBusy = '';
            var isOff = !!(resp && resp.enabled === false);
            var bits = [isOff ? T('merge.useOffDone') : T('merge.useOnDone')];
            if (resp && resp.reason && isOff) {
                bits.push(T('merge.useReason', { reason: resp.reason }));
            }
            var loaded = (resp && resp.loadedModels) || [];
            if (isOff && loaded.length) {
                bits.push(T('merge.useStillLoaded') + ': ' + loaded.join(', '));
            }
            if (resp && resp.persisted === false) {
                bits.push(String(resp.warning || 'not persisted'));
            }
            state.flagHint = bits.join(' · ');
            for (var i = 0; i < state.backends.length; i++) {
                if (state.backends[i].id === backendId) {
                    state.backends[i].disabled = isOff;
                    state.backends[i].disabledReason = isOff ? String((resp && resp.reason) || '') : '';
                }
            }
            if (isOff) {
                // Выключенный узел не может остаться в наборе группы: сервер его
                // всё равно не выберет, а подсвеченный набор выглядел бы рабочим.
                delete state.selected[backendId];
                if (state.masterId === backendId) { state.masterId = ''; }
            }
            render();
        }).catch(function () {
            state.flagBusy = '';
            state.errorKey = 'merge.useFailed';
            render();
        });
    }

    // setBackendRole — POST роли и показ результата без перезагрузки страницы.
    function setBackendRole(backendId, role) {
        state.roleBusy = backendId;
        state.roleHint = '';
        state.errorKey = '';
        render();
        postJSON('/api/v1/backends/' + encodeURIComponent(backendId) + '/role', { role: role })
            .then(function (resp) {
                state.roleBusy = '';
                var node = (resp && resp.rpcNode) || {};
                var bits = [];
                if (resp && resp.role) { bits.push('role=' + resp.role); }
                if (node && node.addr) {
                    bits.push('node=' + node.addr + (node.reachable ? ' reachable' : ' unreachable'));
                }
                if (resp && resp.warning) { bits.push(String(resp.warning)); }
                if (resp && resp.persist_warning) { bits.push(String(resp.persist_warning)); }
                state.roleHint = bits.join(' · ');
                if (state.backends && state.backends.length) {
                    for (var i = 0; i < state.backends.length; i++) {
                        if (state.backends[i].id === backendId) { state.backends[i].role = role; }
                    }
                }
                render();
            })
            .catch(function () {
                state.roleBusy = '';
                state.errorKey = 'merge.roleFailed';
                render();
            });
    }

    // updateModelHint — пересчитать «модель есть на X из Y узлов» без re-render.
    function updateModelHint() {
        var doc = globalThis.document;
        if (!doc || !doc.getElementById) { return; }
        var host = doc.getElementById('bmModelHint');
        if (!host) { return; }
        var text = modelCoverageText(state, state.model);
        host.textContent = text;
        var cov = state.model ? modelCoverage(state, state.model) : null;
        host.className = !cov ? 'bm-model-hint'
            : (cov.have.length === cov.total ? 'bm-model-hint ok'
                : (cov.have.length ? 'bm-model-hint warn' : 'bm-model-hint bad'));
        host.hidden = !text;
    }

    function handleClick(ev) {
        var t = ev && ev.target;
        if (!t || !t.id) { return null; }
        if (t.id === 'bmMeasure') { return measureLink(); }
        if (t.id === 'bmRolesApply') { return applyRolesR770(); }
        // R862: две РАЗНЫЕ кнопки, и это не дубль:
        //   bmBindCheck     — dryRun:true, показывает план и отказы (ничего не меняет);
        //   bmBindApply     — только раскрывает блок подтверждения;
        //   bmBindConfirmOk — единственная кнопка, которая пишет (dryRun:false).
        // Так один случайный клик не может переложить раскладку кластера.
        if (t.id === 'bmBindCheck') { return checkBindingsR862(); }
        if (t.id === 'bmBindApply') { return openBindConfirmR862(); }
        if (t.id === 'bmBindConfirmOk') { return applyBindingsR862(); }
        if (t.id === 'bmBindCancel') { return cancelBindingsR862(); }
        if (t.id === 'bmCheck') { return check(); }
        if (t.id === 'bmApply') { return apply(); }
        if (t.id === 'bmSplit') {
            var groupId = t.getAttribute ? t.getAttribute('data-group') : t.dataset && t.dataset.group;
            return split(groupId);
        }
        return null;
    }

    function reset() {
        state.selected = {};
        state.masterId = '';
        state.plan = null;
        state.report = null;
        state.result = null;
        state.errorKey = '';
        state.splitInfo = null;
        // R862: черновик связки — тоже состояние формы (данные из GET не трогаем:
        // их перечитывает loadBackends).
        state.bindPlan = null;
        state.bindPlanDirty = false;
        state.bindConfirm = false;
        state.bindError = '';
        state.bindHint = '';
    }

    var api = {
        MOUNT_ID: MOUNT_ID,
        state: state,
        mount: mount,
        bindEvents: bindEvents,
        render: render,
        check: check,
        apply: apply,
        split: split,
        reset: reset,
        handleInput: handleInput,
        handleClick: handleClick,
        panelHtml: panelHtml,
        issuesHtml: issuesHtml,
        trafficHtml: trafficHtml,
        autoMount: autoMount,
        // чистые функции
        buildGroup: buildGroup,
        buildApplyPayload: buildApplyPayload,
        buildSplitPayload: buildSplitPayload,
        loadedModelsFor: loadedModelsFor,
        splitConfirmMessage: splitConfirmMessage,
        groupIdFor: groupIdFor,
        rpcEndpointFor: rpcEndpointFor,
        ruleForModel: ruleForModel,
        selectedIDs: selectedIDs,
        loadBackends: loadBackends,
        enrichModels: enrichModels,
        // R250: тумблер «не использовать бэкенд» (тест дергает его напрямую)
        setBackendDisabled: setBackendDisabled,
        // R240: подсказка моделей
        collectModels: collectModels,
        modelCoverage: modelCoverage,
        modelCoverageText: modelCoverageText,
        modelsOfBackend: modelsOfBackend,
        // R862: явная связка «мастер → доноры» (карточка статусов и карточка связок).
        // Экспортируем и карточки, и действия: тест проверяет их напрямую, как и
        // остальные функции модуля.
        nodesCardHtml: nodesCardHtml,
        bindingsCardHtml: bindingsCardHtml,
        bindConfirmHtml: bindConfirmHtml,
        bindResultHtml: bindResultHtml,
        statusChipOf: statusChipOf,
        rpcChipsOf: rpcChipsOf,
        bindBody: bindBody,
        bindingOwnerOf: bindingOwnerOf,
        loadBindingsR862: loadBindingsR862,
        checkBindingsR862: checkBindingsR862,
        applyBindingsR862: applyBindingsR862,
        openBindConfirmR862: openBindConfirmR862,
        cancelBindingsR862: cancelBindingsR862,
        syncBindMasterR862: syncBindMasterR862
    };

    // autoMount — подключение без правок app.js: если контейнер есть, панель
    // рисуется сама. Ошибка загрузки бэкендов не летит в консоль необработанной:
    // она уже нарисована в панели текстом.
    // bindEvents — привязать обработчики к панели ОДИН раз.
    //
    // ЖИВОЙ ДЕФЕКТ (R166, 2026-10-17). Слушателей у панели не было НИКОГДА: в
    // репозитории handleClick/handleInput вызывали только тесты, а autoMount лишь
    // рисовал разметку. То есть кнопки «Проверить», «Применить», «Разъединить»
    // (и новое поле канала) в живом WebUI не срабатывали — панель выглядела
    // рабочей, но клики уходили в пустоту.
    //
    // Почему на КОРНЕ: render() заменяет root.innerHTML, а слушатели на контейнере
    // живут дальше — привязка не нужна на каждой перерисовке.
    function bindEvents() {
        if (!globalThis.document || !globalThis.document.getElementById) { return; }
        var root = globalThis.document.getElementById(MOUNT_ID);
        if (!root || !root.addEventListener) { return; }
        if (root.getAttribute && root.getAttribute('data-bm-bound') === '1') { return; }
        if (root.setAttribute) { root.setAttribute('data-bm-bound', '1'); }
        root.addEventListener('click', function (e) {
            var res = handleClick(e);
            if (res && typeof res.catch === 'function') {
                // Отказ показывается в панели (state.errorKey), поэтому здесь только
                // гасим unhandled rejection.
                res.catch(function () {});
            }
        });
        root.addEventListener('input', handleInput);
        root.addEventListener('change', handleInput);
    }

    // onLanguageChanged — перерисовать панель при смене языка интерфейса.
    //
    // ЖИВОЙ ДЕФЕКТ (R238e). Панель рисуется JS-ом один раз (mount) с T() на
    // момент отрисовки. Переключатель языка в шапке переводит только data-i18n
    // разметку, поэтому «Объединение бэкендов» оставалось на прежнем языке до
    // перезагрузки страницы. Теперь на i18n:changed панель перерисовывается из
    // того же state (выбор узлов/мастера/стратегия сохраняются).
    function onLanguageChanged() {
        state.lang = (globalThis.I18N && globalThis.I18N.getLang) ? globalThis.I18N.getLang() : state.lang;
        if (!globalThis.document || !globalThis.document.getElementById) { return; }
        var root = globalThis.document.getElementById(MOUNT_ID);
        // Панель ещё не смонтирована (или mount в процессе) — перерисовывать нечего.
        if (!root || !root.innerHTML) { return; }
        render(MOUNT_ID);
    }

    if (globalThis.window && globalThis.window.addEventListener) {
        globalThis.window.addEventListener('i18n:changed', onLanguageChanged);
    }

    function autoMount() {
        if (!globalThis.document || !globalThis.document.getElementById) { return; }
        if (!globalThis.document.getElementById(MOUNT_ID)) { return; }
        mount(MOUNT_ID).then(bindEvents, bindEvents);
    }

    if (globalThis.document) {
        if (globalThis.document.readyState === 'loading' && globalThis.document.addEventListener) {
            globalThis.document.addEventListener('DOMContentLoaded', autoMount);
        } else if (typeof setTimeout === 'function') {
            setTimeout(autoMount, 0);
        }
    }

    if (typeof window !== 'undefined') { window.BackendMerge = api; }
    if (typeof module !== 'undefined' && module.exports) { module.exports = api; }
})();
