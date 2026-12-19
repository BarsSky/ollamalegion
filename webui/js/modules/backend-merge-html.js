// backend-merge-html.js — R628/R3 (2026-12-09): HTML-рендеринг окна
// «Объединение бэкендов», вынесенный из backend-merge.js.
//
// ЗАЧЕМ. Файл backend-merge.js перешагнул порог R628 (>= 1500 строк), а страж
// tests/structure_ratchet_r628_test.go требует резать слои, а не растить файл.
// Здесь — только чистые сборщики разметки: они принимают состояние формой
// (st) и возвращают HTML; сети, DOM и глобального состояния не трогают.
// backend-merge.js оборачивает их одноимёнными функциями, поэтому остальной
// код и тесты (backend-merge-dom.test.js, backend-bindings-r862.test.js) не
// менялись. Подключение: index.html грузит этот файл ПЕРЕД backend-merge.js;
// в Node тесты он подтягивается через require из backend-merge.js.
//
// Контракт: create(T, escapeHtml) -> объект с функциями рендеринга.
(function () {
    'use strict';

    function create(T, escapeHtml) {
    // groupIdFor — id группы из имени модели (тот же вид, что предлагает сервер).
    function groupIdFor(model) {
        var id = String(model || '').toLowerCase().replace(/[^a-z0-9]+/g, '-').replace(/^-+|-+$/g, '');
        if (!id) { id = 'model'; }
        return 'group-' + id.slice(0, 48);
    }

    function selectedIDs(st) {
        return Object.keys(st.selected).filter(function (id) { return st.selected[id]; });
    }

    function backendByID(st, id) {
        for (var i = 0; i < st.backends.length; i++) {
            if (st.backends[i].id === id) { return st.backends[i]; }
        }
        return null;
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
        var checked = node.checkedAt
            ? ' ' + chipHtml(T('merge.nodes.rpcCheckedAt', { at: formatAt862(node.checkedAt) }), 'muted')
            : '';
        var serves = b && b.donorServes;
        if (serves && serves.known === true) {
            if (serves.totalLayers > 0) {
                var names = (serves.models || []).map(function (m) { return m.model + ' ' + m.layers; }).join(', ');
                out.push(chipHtml(T('merge.nodes.donorServes', { layers: String(serves.totalLayers), models: names }), 'ok'));
            } else {
                out.push(chipHtml(T('merge.nodes.donorServesZero'), 'muted'));
            }
        }
        return out.join(' ') + checked;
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
        var nodesStatusAt = st.bindStatusAt
            ? '<div class="bm-hint" id="bmNodesStatusAt">' +
              escapeHtml(T('merge.bindings.statusAt', { at: String(st.bindStatusAt) })) + '</div>'
            : '';
        return '<div class="bm-roles" id="bmNodesCard">' +
            '<strong>' + escapeHtml(T('merge.roles.title')) + '</strong>' +
            '<div class="bm-hint">' + escapeHtml(T('merge.nodes.hint')) + '</div>' +
            '<div class="bm-hint">' + escapeHtml(T('merge.roles.hint')) + '</div>' +
            // Подзаголовок стола: карточка отвечает на два вопроса — «что с узлом»
            // и «какая у него роль». Первый и называет этот подзаголовок.
            '<div class="bm-subhead">' + escapeHtml(T('merge.nodes.title')) + '</div>' +
            nodesStatusAt +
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
            '<button type="button" class="btn btn-secondary" id="bmNodesStatusRefresh"' +
            (st.bindBusy ? ' disabled' : '') + '>' + escapeHtml(T('merge.bindings.refreshStatus')) + '</button>' +
            '<button type="button" class="btn btn-primary" id="bmRolesApply"' +
            (st.roleApplyBusy ? ' disabled' : '') + '>' + escapeHtml(T('merge.apply')) + '</button>' +
            '</div>' + hint + '</div>';
    }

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

    // bindHistoryHtml — R928: свёрнутая история применений связки. Показывает
    // последние записи (новые сверху): время, кто применил, мастер → доноры и
    // признаки деградации/отложенных ролей.
    function bindHistoryHtml(st) {
        var entries = (st && Array.isArray(st.bindHistory)) ? st.bindHistory : [];
        if (!entries.length) { return ''; }
        var rows = entries.slice().reverse().map(function (entry) {
            if (!entry || typeof entry !== 'object') { return ''; }
            var masters = Array.isArray(entry.masters) ? entry.masters : [];
            if (!masters.length && entry.bindings && typeof entry.bindings === 'object') {
                masters = Object.keys(entry.bindings).map(function (id) {
                    return { masterId: id, donorIds: entry.bindings[id] };
                });
            }
            var summary = masters.map(function (m) {
                var donors = (m && Array.isArray(m.donorIds) ? m.donorIds : []).map(function (id) {
                    return nodeLabel(st, id);
                }).join(', ');
                var line = nodeLabel(st, m && m.masterId) + ' → ' + (donors || '—');
                if (m && m.degraded) { line += ' [' + T('merge.bindings.history.degraded') + ']'; }
                return line;
            }).join('; ');
            var actor = entry.actor ? T('merge.bindings.history.actor', { actor: String(entry.actor) }) : '';
            var at = formatAt862(entry.at);
            var deferred = (entry.deferred && entry.deferred.length)
                ? T('merge.bindings.history.deferred', { count: String(entry.deferred.length) })
                : '';
            return '<div class="bm-bind-history-item">' +
                '<div class="bm-hint">' + escapeHtml(at) + (actor ? ' · ' + escapeHtml(actor) : '') + '</div>' +
                '<div>' + escapeHtml(summary || '—') + '</div>' +
                (deferred ? '<div class="bm-hint">' + escapeHtml(deferred) + '</div>' : '') +
            '</div>';
        }).join('');
        return '<details class="bm-bind-history" id="bmBindHistory">' +
            '<summary>' + escapeHtml(T('merge.bindings.history.title', { count: String(entries.length) })) + '</summary>' +
            rows + '</details>';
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
            '<button type="button" class="btn btn-secondary" id="bmBindStatusRefresh"' +
            (st.bindBusy ? ' disabled' : '') + '>' + escapeHtml(T('merge.bindings.refreshStatus')) + '</button>' +
            '<button type="button" class="btn btn-secondary" id="bmBindCheck"' +
            (st.bindBusy ? ' disabled' : '') + '>' + escapeHtml(T('merge.bindings.check')) + '</button>' +
            '<button type="button" class="btn btn-primary" id="bmBindApply"' +
            (canApply ? '' : ' disabled') + '>' + escapeHtml(T('merge.bindings.apply')) + '</button>' +
            '</div>' + hint + error + stale + bindConfirmHtml(st) + bindResultHtml(st) +
            bindHistoryHtml(st) + '</div>';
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
            '<details class="bm-advanced" id="bmAdvanced"' + (st.advancedOpen ? ' open' : '') + '>' +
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

        return {
            actionHintHtml: actionHintHtml,
            assignedElsewhere: assignedElsewhere,
            backendByID: backendByID,
            backendsHtml: backendsHtml,
            bindConfirmHtml: bindConfirmHtml,
            bindHistoryHtml: bindHistoryHtml,
            bindMasters: bindMasters,
            bindResultHtml: bindResultHtml,
            bindingOwnerOf: bindingOwnerOf,
            bindingsCardHtml: bindingsCardHtml,
            checkLabel: checkLabel,
            chipHtml: chipHtml,
            collectModels: collectModels,
            describeFirstPlan: describeFirstPlan,
            effectiveMasterId: effectiveMasterId,
            formatAt862: formatAt862,
            groupIdFor: groupIdFor,
            groupsHtml: groupsHtml,
            issuesHtml: issuesHtml,
            levelLabel: levelLabel,
            loadedModelsFor: loadedModelsFor,
            modelCoverage: modelCoverage,
            modelCoverageHtml: modelCoverageHtml,
            modelCoverageText: modelCoverageText,
            modelNamesOf: modelNamesOf,
            modelOptionsHtml: modelOptionsHtml,
            nodeLabel: nodeLabel,
            nodesCardHtml: nodesCardHtml,
            nowLabel862: nowLabel862,
            panelHtml: panelHtml,
            resultHtml: resultHtml,
            roleOfNode: roleOfNode,
            rpcChipsOf: rpcChipsOf,
            selectedIDs: selectedIDs,
            splitConfirmMessage: splitConfirmMessage,
            statusChipOf: statusChipOf,
            trafficHtml: trafficHtml,
            trafficOf: trafficOf,
            warnItemsHtml: warnItemsHtml,
            warningsAsIssues: warningsAsIssues
        };
    }

    var api = { create: create };
    if (typeof window !== 'undefined') { window.BackendMergeHtml = api; }
    if (typeof module !== 'undefined' && module.exports) { module.exports = api; }
})();
