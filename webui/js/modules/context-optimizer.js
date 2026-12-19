// context-optimizer.js — R914 (2026-12-19): блок «Оптимизатор контекста».
//
// ЗАЧЕМ. C0-бэкенд отдаёт отдельный JSON-конфиг (не числовой реестр горячих
// настроек): режимы off/shadow/auto/on, политика trim/hybrid, сводка, исполнитель,
// бюджеты, пороги, allow/deny. Здесь — административная форма, полный
// выключатель, диагностика/аудит и встроенная справка.
//
// КОНТРАКТ. Все запросы идут через Api.contextOptimizer (api.js), GET/PUT
// /api/v1/context-optimizer и POST /reset. Запись на сервере доступна только
// администратору; viewer видит значения, но поля disabled. После успешного
// сохранения форма перерисовывается из ответа сервера, черновик не теряется
// при ошибке валидации (сообщение показывается без перерисовки).
(function () {
    'use strict';

    var PANEL_ID = 'contextOptimizerPanel';

    // Описание полей — единственный источник и для разметки, и для сбора
    // payload. Порядок групп задаёт порядок на форме.
    var MODE_OPTIONS = [
        { value: 'off', key: 'contextopt.mode.off', fallback: 'off — выключен' },
        { value: 'shadow', key: 'contextopt.mode.shadow', fallback: 'shadow — только план/метрики' },
        { value: 'auto', key: 'contextopt.mode.auto', fallback: 'auto — только allowlist' },
        { value: 'on', key: 'contextopt.mode.on', fallback: 'on — включён' }
    ];
    var POLICY_OPTIONS = [
        { value: 'trim', key: 'contextopt.policy.trim', fallback: 'trim — детерминированная обрезка' },
        { value: 'hybrid', key: 'contextopt.policy.hybrid', fallback: 'hybrid — trim + сводка' }
    ];
    var SUMMARY_OPTIONS = [
        { value: 'off', key: 'contextopt.summary.off', fallback: 'off — без сводки' },
        { value: 'async', key: 'contextopt.summary.async', fallback: 'async — сводка между ходами' }
    ];
    var EXECUTOR_OPTIONS = [
        { value: 'same_backend', key: 'contextopt.executor.same_backend', fallback: 'same_backend — тот же бэкенд/модель' },
        { value: 'dedicated', key: 'contextopt.executor.dedicated', fallback: 'dedicated — выбранные ниже бэкенд/модель' }
    ];

    var FIELD_DEFS = {
        mode: { labelKey: 'contextopt.field.mode', fallback: 'Режим', hintKey: 'contextopt.hint.mode', kind: 'select', options: MODE_OPTIONS },
        policy: { labelKey: 'contextopt.field.policy', fallback: 'Политика', hintKey: 'contextopt.hint.policy', kind: 'select', options: POLICY_OPTIONS },
        summary: { labelKey: 'contextopt.field.summary', fallback: 'Сводка', hintKey: 'contextopt.hint.summary', kind: 'select', options: SUMMARY_OPTIONS },
        executor: { labelKey: 'contextopt.field.executor', fallback: 'Исполнитель', hintKey: 'contextopt.hint.executor', kind: 'select', options: EXECUTOR_OPTIONS },
        backend: { labelKey: 'contextopt.field.backend', fallback: 'Бэкенд исполнителя', hintKey: 'contextopt.hint.backend', kind: 'text' },
        model: { labelKey: 'contextopt.field.model', fallback: 'Модель исполнителя', hintKey: 'contextopt.hint.model', kind: 'text' },
        window: { labelKey: 'contextopt.field.window', fallback: 'Окно исполнителя, токенов', hintKey: 'contextopt.hint.window', kind: 'int' },
        maxPromptTokens: { labelKey: 'contextopt.field.maxPromptTokens', fallback: 'Бюджет промпта, токенов', hintKey: 'contextopt.hint.maxPromptTokens', kind: 'int' },
        triggerPct: { labelKey: 'contextopt.field.triggerPct', fallback: 'Порог срабатывания, %', hintKey: 'contextopt.hint.triggerPct', kind: 'int' },
        targetPct: { labelKey: 'contextopt.field.targetPct', fallback: 'Цель после сжатия, %', hintKey: 'contextopt.hint.targetPct', kind: 'int' },
        reserveTokens: { labelKey: 'contextopt.field.reserveTokens', fallback: 'Резерв под ответ, токенов', hintKey: 'contextopt.hint.reserveTokens', kind: 'int' },
        keepRelevancePct: { labelKey: 'contextopt.field.keepRelevancePct', fallback: 'Сохранить содержание, %', hintKey: 'contextopt.hint.keepRelevancePct', kind: 'int' },
        toolTrimChars: { labelKey: 'contextopt.field.toolTrimChars', fallback: 'Предел tool-вывода, символов', hintKey: 'contextopt.hint.toolTrimChars', kind: 'int' },
        ttlSec: { labelKey: 'contextopt.field.ttlSec', fallback: 'TTL состояния, сек', hintKey: 'contextopt.hint.ttlSec', kind: 'int' },
        maxSessions: { labelKey: 'contextopt.field.maxSessions', fallback: 'Максимум сессий', hintKey: 'contextopt.hint.maxSessions', kind: 'int' },
        maxCompactionsPerTurn: { labelKey: 'contextopt.field.maxCompactionsPerTurn', fallback: 'Сжатий за ход (0 = без лимита)', hintKey: 'contextopt.hint.maxCompactionsPerTurn', kind: 'int' },
        clientsAllow: { labelKey: 'contextopt.field.clientsAllow', fallback: 'Allowlist клиентов', hintKey: 'contextopt.hint.clientsAllow', kind: 'csv' },
        clientsDeny: { labelKey: 'contextopt.field.clientsDeny', fallback: 'Denylist клиентов', hintKey: 'contextopt.hint.clientsDeny', kind: 'csv' }
    };

    var GROUPS = [
        {
            titleKey: 'contextopt.group.executor', titleFallback: 'Режим и исполнитель',
            fields: ['mode', 'policy', 'summary', 'executor', 'backend', 'model', 'window']
        },
        {
            titleKey: 'contextopt.group.budget', titleFallback: 'Бюджеты и пороги',
            fields: ['maxPromptTokens', 'triggerPct', 'targetPct', 'reserveTokens', 'keepRelevancePct']
        },
        {
            titleKey: 'contextopt.group.state', titleFallback: 'Память, tool-выводы и клиенты',
            fields: ['toolTrimChars', 'ttlSec', 'maxSessions', 'maxCompactionsPerTurn', 'clientsAllow', 'clientsDeny']
        }
    ];

    var state = {
        loaded: false,
        unavailable: false,
        error: '',
        snapshot: null,
        sessions: [],
        sessionsError: '',
        previewBody: '',
        previewSessionId: '',
        previewWindow: '',
        previewClient: '',
        previewResult: null,
        previewError: '',
        previewMessage: '',
        dirty: false,
        busy: false,
        message: '',
        messageKind: ''
    };

    function t(key, fallback, vars) {
        if (window.I18N && typeof window.I18N.t === 'function') {
            return window.I18N.t(key, vars);
        }
        var s = (fallback === undefined || fallback === null) ? key : String(fallback);
        if (vars) {
            Object.keys(vars).forEach(function (k) {
                s = s.split('{' + k + '}').join(String(vars[k]));
            });
        }
        return s;
    }

    function esc(s) {
        if (s === null || s === undefined) return '';
        return String(s).replace(/&/g, '&amp;').replace(/</g, '&lt;')
            .replace(/>/g, '&gt;').replace(/"/g, '&quot;').replace(/'/g, '&#39;');
    }

    function rootEl() {
        return (typeof document !== 'undefined' && document.getElementById)
            ? document.getElementById(PANEL_ID) : null;
    }

    function api() {
        return (window.Api && window.Api.contextOptimizer) || null;
    }

    function isAdmin() {
        try {
            if (window.Auth && typeof window.Auth.isAdmin === 'function') {
                return !!window.Auth.isAdmin();
            }
        } catch (e) { /* auth сломан — деградируем к «можно попробовать» */ }
        return true;
    }

    function errorText(err) {
        if (err && err.body) {
            if (typeof err.body === 'string') return err.body;
            if (err.body.error) return String(err.body.error);
        }
        if (err && err.message) return String(err.message);
        return String(err || 'unknown error');
    }

    function labelsFor(options) {
        var out = {};
        options.forEach(function (o) { out[o.value] = t(o.key, o.fallback); });
        return out;
    }

    function modeText(value) {
        var hit = MODE_OPTIONS.filter(function (o) { return o.value === value; })[0];
        return hit ? t(hit.key, hit.fallback) : String(value || '');
    }

    function summaryStateText(value) {
        switch (value) {
        case 'pending':
            return t('contextopt.session.state.pending', 'готовится');
        case 'ready':
            return t('contextopt.session.state.ready', 'готова');
        case 'failed':
            return t('contextopt.session.state.failed', 'ошибка');
        default:
            return t('contextopt.session.state.none', 'нет');
        }
    }

    function formatTime(value) {
        try {
            var d = new Date(value);
            if (!isNaN(d.getTime())) return d.toLocaleString();
        } catch (e) { /* ignore */ }
        return String(value || '');
    }

    function fieldHtml(name, value, disabled) {
        var def = FIELD_DEFS[name];
        if (!def) return '';
        var id = 'co-' + name;
        var label = t(def.labelKey, def.fallback);
        var hint = def.hintKey ? t(def.hintKey, '') : '';
        var control = '';
        var common = ' id="' + id + '" class="form-control" data-co-field="' + name + '"' +
            (disabled ? ' disabled' : '');
        if (def.kind === 'select') {
            var current = String(value === null || value === undefined ? '' : value);
            control = '<select' + common + '>' + def.options.map(function (o) {
                var labelText = t(o.key, o.fallback);
                return '<option value="' + esc(o.value) + '"' +
                    (o.value === current ? ' selected' : '') + '>' + esc(labelText) + '</option>';
            }).join('') + '</select>';
        } else if (def.kind === 'csv') {
            var csv = Array.isArray(value) ? value.join(', ') : String(value || '');
            control = '<input type="text"' + common + ' value="' + esc(csv) + '" autocomplete="off" ' +
                'placeholder="cline, openwebui">';
        } else if (def.kind === 'int') {
            control = '<input type="number" step="1"' + common + ' value="' + esc(value) + '">';
        } else {
            control = '<input type="text"' + common + ' value="' + esc(value || '') + '" autocomplete="off">';
        }
        return '<label class="form-group" for="' + id + '">' +
            '<span class="form-label">' + esc(label) + '</span>' +
            control +
            (hint ? '<span class="form-hint" style="color:var(--text-muted);font-size:var(--font-size-xs)">' +
                esc(hint) + '</span>' : '') +
            '</label>';
    }

    function fieldsHtml(cfg, disabled) {
        return GROUPS.map(function (group) {
            return '<h5 class="settings-subheader" style="margin-top:14px">' +
                esc(t(group.titleKey, group.titleFallback)) + '</h5>' +
                '<div style="display:grid;grid-template-columns:repeat(auto-fit,minmax(240px,1fr));gap:12px">' +
                group.fields.map(function (name) {
                    return fieldHtml(name, cfg ? cfg[name] : undefined, disabled);
                }).join('') +
                '</div>';
        }).join('');
    }

    function warningsHtml(snap) {
        var warnings = (snap && snap.warnings) || [];
        if (!warnings.length) return '';
        return '<div class="contextopt-warnings" role="status" ' +
            'style="margin:12px 0;padding:10px 12px;border-radius:8px;background:rgba(245,158,11,0.10);border:1px solid rgba(245,158,11,0.45)">' +
            '<strong>' + esc(t('contextopt.warnings.title', 'Предупреждения')) + '</strong>' +
            '<ul style="margin:6px 0 0 18px">' + warnings.map(function (w) {
                return '<li>' + esc(w) + '</li>';
            }).join('') + '</ul></div>';
    }

    function auditHtml(snap) {
        var audit = (snap && snap.audit) || [];
        if (!audit.length) {
            return '<p style="color:var(--text-muted);font-size:var(--font-size-sm);margin:6px 0">' +
                esc(t('contextopt.audit.empty', 'Изменений ещё не было.')) + '</p>';
        }
        var actionLabels = {
            update: t('contextopt.audit.update', 'изменение'),
            reset: t('contextopt.audit.reset', 'сброс')
        };
        var items = audit.slice().reverse().slice(0, 12).map(function (entry) {
            var changes = (entry.changes || []).map(function (ch) {
                var def = FIELD_DEFS[ch.field];
                var fieldLabel = def ? t(def.labelKey, def.fallback) : ch.field;
                return fieldLabel + ': ' + (ch.old || '∅') + ' → ' + (ch.new || '∅');
            }).join('; ');
            return '<li style="margin:4px 0">' + esc(formatTime(entry.time)) + ' · ' +
                esc(entry.actor || 'unknown') + ' · ' +
                esc(actionLabels[entry.action] || entry.action) +
                (changes ? ': ' + esc(changes) : '') + '</li>';
        }).join('');
        return '<details style="margin-top:8px"><summary>' +
            esc(t('contextopt.audit.title', 'Аудит изменений')) + ' (' + audit.length + ')</summary>' +
            '<ul style="margin:6px 0 0 18px;font-size:var(--font-size-xs)">' + items + '</ul></details>';
    }

    function helpHtml() {
        function p(key, fallback) {
            return '<p>' + esc(t(key, fallback)) + '</p>';
        }
        return '<details class="contextopt-help" style="margin-top:14px;border-top:1px solid var(--border-color, #333);padding-top:10px">' +
            '<summary style="cursor:pointer;font-weight:600">' +
            esc(t('contextopt.help.title', 'Справка по настройке и управлению')) + '</summary>' +
            '<div style="margin-top:8px;font-size:var(--font-size-sm);line-height:1.55">' +
            p('contextopt.help.intro', 'Оптимизатор уменьшает длинную историю до отправки в модель, не заменяя рост окна: страж по-прежнему сверяет исходную историю клиента.') +
            p('contextopt.help.disable', 'Полное отключение: выберите режим off и сохраните. Тогда запросы не меняются и оптимизатор не вызывается. Кнопка «Сбросить» возвращает все значения по умолчанию, в том числе off.') +
            p('contextopt.help.modes', 'shadow считает план и метрики, не меняя запрос; auto работает только для клиентов из allowlist; on — для всех, кроме denylist. Начинайте с shadow и проверяйте диагностику.') +
            p('contextopt.help.activation', 'Проактивно (по бюджету) оптимизатор работает, если задан maxPromptTokens или triggerPct меньше 100. Если заданы maxPromptTokens=0 и triggerPct=100, он вмешивается только когда рост окна невозможен или заблокирован — рост окна остаётся первым; для 8-ГБ профиля это безопасное включение по умолчанию.') +
            '<p><strong>' + esc(t('contextopt.help.examples_title', 'Примеры профилей (ориентир, не догма)')) + '</strong></p>' +
            '<ul style="margin:6px 0 0 18px">' +
            '<li>' + esc(t('contextopt.help.example.8gb', '8 ГБ / 8–32k: policy=trim, summary=off, executor=same_backend; maxPromptTokens=0, triggerPct=100, targetPct=80: сжимать только у переполнения.')) + '</li>' +
            '<li>' + esc(t('contextopt.help.example.second', 'Второй стенд, 2×A10, окно 131072 / клиент Cline 96k: window=131072, maxPromptTokens=96000, triggerPct=85, targetPct=70, summary=off или async, executor=same_backend или dedicated. Значения — стартовая точка, проверяйте на замерах.')) + '</li>' +
            '<li>' + esc(t('contextopt.help.example.big', '80+ ГБ / 1M: бюджет 0, triggerPct=60–80, targetPct=40–60, dedicated-исполнитель и async-сводка; проверяйте качество и стоимость prefill.')) + '</li>' +
            '</ul>' +
            p('contextopt.help.management', 'Настройки применяются без рестарта и сохраняются в context-optimizer.json рядом с state.json; изменения делает только администратор, в аудит пишутся поля и значения без текста переписки. Состояние сессий живёт только в памяти и ограничено TTL/LRU.') +
            p('contextopt.help.summary', 'Сводка работает только при policy=hybrid и summary=async: dropped-сообщения уходят в фоновый вызов модели, а готовый текст применяется со следующего запроса (пока его нет — действует детерминированный trim). keepRelevancePct задаёт бюджет сводки и глубину trim. Текст сводки не пишется в лог, API и на диск.') +
            p('contextopt.help.preview', 'Dry-run «Предпросмотр» доступен только администратору: вставьте JSON chat-запроса, при желании выберите сессию для кешированной сводки и нажмите кнопку. Он использует текущие значения формы, ничего не сохраняет, не меняет live-сессии и не вызывает модель; wouldApply показывает, применилось бы это в текущем режиме.') +
            p('contextopt.help.c3', 'C3: при выборе жертв trim учитываются свежесть, пересечение с последним вопросом (слова и 4-граммы), роль и размер; system, последние два хода и tool-группы защищены. Если клиент сам сжимает историю (заголовок X-Client-Compaction, маркер в начале сообщения или сокращение истории в той же сессии), оптимизатор уступает, а auto для этого клиента отключается до истечения TTL.') +
            p('contextopt.help.sessions', 'Сессии живут только в памяти процесса; TTL и LRU удаляют их автоматически. Список ниже показывает метаданные, но не текст сводки; администратор может закрыть одну сессию или все. maxCompactionsPerTurn ограничивает число сжатий для одного хода (по последнему user-сообщению).') +
            p('contextopt.help.limits', 'Сводка — потеря сжатия: она не обратима. Сначала проверяйте trim/shadow. 100% keepRelevance запрещено, больше 90 — почти без сжатия. При off никакие параметры не действуют.') +
            '</div></details>';
    }

    function statusHtml(snap) {
        var persisted = snap && snap.persisted;
        var stage = (snap && snap.stage) || 'C2';
        var storageText = persisted
            ? t('contextopt.status.persisted', 'Хранение: файл')
            : t('contextopt.status.memory', 'Хранение: только в памяти');
        return '<div class="contextopt-status" style="display:flex;flex-wrap:wrap;gap:8px;align-items:center;margin:8px 0 12px">' +
            '<span class="badge badge-info">' + esc(t('contextopt.status.mode', 'Режим')) + ': ' + esc(modeText(snap && snap.mode)) + '</span>' +
            '<span class="badge badge-secondary">' + esc(t('contextopt.status.stage', 'Этап')) + ': ' + esc(stage) + '</span>' +
            '<span class="badge badge-secondary">' + esc(storageText) + '</span>' +
            '</div>';
    }

    function runtimeHtml(snap) {
        var rt = snap && snap.runtime;
        if (!rt || (!rt.calls && !rt.changed && !rt.summaryCalls && !rt.summaryApplied &&
            !rt.summaryFallbacks && !rt.compactionLimitHits && !rt.selfCompactionDetected)) return '';
        function badge(labelKey, fallback, value) {
            return '<span class="badge badge-secondary">' + esc(t(labelKey, fallback)) + ': ' +
                esc(value === undefined || value === null ? 0 : value) + '</span>';
        }
        var extra = '';
        if (rt.summaryCalls || rt.summaryApplied || rt.summaryFailed || rt.summaryFallbacks) {
            extra += badge('contextopt.runtime.summary_calls', 'сводок запущено', rt.summaryCalls) +
                badge('contextopt.runtime.summary_ok', 'сводок готово', rt.summarySucceeded) +
                badge('contextopt.runtime.summary_failed', 'сводок с ошибкой', rt.summaryFailed) +
                badge('contextopt.runtime.summary_applied', 'сводок применено', rt.summaryApplied) +
                badge('contextopt.runtime.summary_fallbacks', 'fallback dedicated', rt.summaryFallbacks);
        }
        if (rt.compactionLimitHits) {
            extra += badge('contextopt.runtime.limit_hits', 'лимит сжатий', rt.compactionLimitHits);
        }
        if (rt.selfCompactionDetected) {
            extra += badge('contextopt.runtime.self_compaction', 'self-compaction', rt.selfCompactionDetected);
        }
        if (rt.lastSkipReason) {
            extra += '<span class="badge badge-secondary">' +
                esc(t('contextopt.runtime.last_skip', 'последний skip')) + ': ' + esc(rt.lastSkipReason) + '</span>';
        }
        return '<div class="contextopt-runtime" style="display:flex;flex-wrap:wrap;gap:8px;align-items:center;margin:0 0 10px">' +
            '<span style="font-weight:600">' + esc(t('contextopt.runtime.title', 'Статистика')) + ':</span>' +
            badge('contextopt.runtime.calls', 'вызовов', rt.calls) +
            badge('contextopt.runtime.applied', 'применено', rt.applied) +
            badge('contextopt.runtime.shadow', 'shadow', rt.shadow) +
            badge('contextopt.runtime.saved', 'сэкономлено токенов', rt.tokensSaved) +
            badge('contextopt.runtime.messages', 'удалено сообщений', rt.messagesRemoved) +
            badge('contextopt.runtime.tool_trims', 'обрезано tool-выводов', rt.toolOutputsTrimmed) +
            extra +
            '</div>';
    }

    function sourceText(value) {
        switch (value) {
        case 'headers':
            return t('contextopt.session.source.headers', 'заголовки');
        case 'body':
            return t('contextopt.session.source.body', 'тело');
        case 'conv-hash':
            return t('contextopt.session.source.conv-hash', 'отпечаток');
        case 'request-id':
            return t('contextopt.session.source.request-id', 'request id');
        default:
            return t('contextopt.session.source.none', '—');
        }
    }

    function previewStateText(value) {
        switch (value) {
        case 'disabled':
            return t('contextopt.preview.state.disabled', 'не используется');
        case 'not_needed':
            return t('contextopt.preview.state.not_needed', 'не требуется');
        case 'ready':
            return t('contextopt.session.state.ready', 'готова');
        case 'pending':
            return t('contextopt.session.state.pending', 'готовится');
        case 'failed':
            return t('contextopt.session.state.failed', 'ошибка');
        default:
            return t('contextopt.session.state.none', 'нет');
        }
    }

    function prettyJson(value) {
        if (value === null || value === undefined) return '';
        try { return JSON.stringify(value, null, 2); } catch (e) { return String(value); }
    }

    function sessionsHtml(admin) {
        var list = state.sessions || [];
        var title = t('contextopt.sessions.title', 'Сессии в памяти') + ' (' + list.length + ')';
        var hint = t('contextopt.sessions.hint',
            'Текст сводки не показывается: он хранится только в памяти и удаляется по TTL/LRU.');
        var clearBtn = admin
            ? '<button type="button" class="btn btn-secondary" data-co-action="clear-sessions">' +
              esc(t('contextopt.sessions.clear', 'Очистить все сессии')) + '</button>'
            : '';
        var head = '<div style="display:flex;flex-wrap:wrap;align-items:center;justify-content:space-between;gap:8px;margin-top:16px">' +
            '<div><h5 class="settings-subheader" style="margin:0">' + esc(title) + '</h5>' +
            '<span style="color:var(--text-muted);font-size:var(--font-size-xs)">' + esc(hint) + '</span></div>' +
            clearBtn + '</div>';
        if (state.sessionsError) {
            head += '<p style="color:var(--danger,#f85149);font-size:var(--font-size-sm)">' +
                esc(t('contextopt.sessions.error', 'Не удалось получить список сессий: {error}', { error: state.sessionsError })) +
                '</p>';
        }
        if (!list.length) {
            return '<div class="contextopt-sessions">' + head +
                '<p style="color:var(--text-muted);font-size:var(--font-size-sm);margin:6px 0">' +
                esc(t('contextopt.sessions.empty', 'Активных сессий нет.')) + '</p></div>';
        }
        var rows = list.slice(0, 20).map(function (s) {
            var action = admin
                ? '<td><button type="button" class="btn btn-secondary" data-co-session-delete="' +
                  esc(s.id) + '">' + esc(t('contextopt.sessions.close', 'Закрыть')) + '</button></td>'
                : '';
            return '<tr>' +
                '<td><code>' + esc(s.id || '') + '</code></td>' +
                '<td>' + esc(sourceText(s.source)) + '</td>' +
                '<td>' + esc(s.model || '') + '</td>' +
                '<td>' + esc(s.client || '') + '</td>' +
                '<td>' + esc(s.compactions || 0) + '</td>' +
                '<td>' + esc(summaryStateText(s.summaryState)) +
                    (s.summaryError ? ' <span style="color:var(--text-muted)">(' + esc(s.summaryError) + ')</span>' : '') +
                '</td>' +
                '<td>' + esc(formatTime(s.updatedAt)) + '</td>' + action +
                '</tr>';
        }).join('');
        var actionHeader = admin ? '<th></th>' : '';
        var tail = list.length > 20
            ? '<p style="color:var(--text-muted);font-size:var(--font-size-xs)">' +
              esc(t('contextopt.sessions.more', 'Показаны первые 20 из {count}.', { count: list.length })) + '</p>'
            : '';
        return '<div class="contextopt-sessions">' + head +
            '<div style="overflow:auto;margin-top:6px"><table style="width:100%;font-size:var(--font-size-xs);border-collapse:collapse">' +
            '<thead><tr>' +
            '<th>' + esc(t('contextopt.sessions.col.id', 'ID')) + '</th>' +
            '<th>' + esc(t('contextopt.sessions.col.source', 'Источник')) + '</th>' +
            '<th>' + esc(t('contextopt.sessions.col.model', 'Модель')) + '</th>' +
            '<th>' + esc(t('contextopt.sessions.col.client', 'Клиент')) + '</th>' +
            '<th>' + esc(t('contextopt.sessions.col.compactions', 'Сжатий')) + '</th>' +
            '<th>' + esc(t('contextopt.sessions.col.summary', 'Сводка')) + '</th>' +
            '<th>' + esc(t('contextopt.sessions.col.updated', 'Обновлена')) + '</th>' +
            actionHeader +
            '</tr></thead><tbody>' + rows + '</tbody></table></div>' + tail + '</div>';
    }

    function previewResultHtml() {
        var r = state.previewResult;
        if (!r) return '';
        var summary = r.summary || {};
        var parts = [];
        parts.push('<div style="display:flex;flex-wrap:wrap;gap:8px;margin:6px 0">' +
            '<span class="badge badge-secondary">' + esc(t('contextopt.preview.configured_mode', 'Режим конфига')) + ': ' + esc(r.configuredMode || '') + '</span>' +
            '<span class="badge badge-secondary">' + esc(t('contextopt.preview.would_apply', 'Применилось бы сейчас')) + ': ' + esc(r.wouldApply ? t('contextopt.preview.yes', 'да') : t('contextopt.preview.no', 'нет')) + '</span>' +
            '<span class="badge badge-secondary">' + esc(t('contextopt.preview.tokens_before', 'Токенов до')) + ': ' + esc((r.plan && r.plan.beforeTokens) || 0) + '</span>' +
            '<span class="badge badge-secondary">' + esc(t('contextopt.preview.tokens_after', 'После trim')) + ': ' + esc((r.plan && r.plan.afterTokens) || 0) + '</span>' +
            '<span class="badge badge-secondary">' + esc(t('contextopt.preview.messages_removed', 'Удалено сообщений')) + ': ' + esc((r.plan && r.plan.messagesRemoved) || 0) + '</span>' +
            '</div>');
        if (Array.isArray(r.warnings) && r.warnings.length) {
            parts.push('<div class="contextopt-warnings" style="margin:8px 0;padding:8px 10px;border-radius:8px;background:rgba(245,158,11,0.10);border:1px solid rgba(245,158,11,0.45)">' +
                '<strong>' + esc(t('contextopt.preview.warnings', 'Предупреждения')) + '</strong><ul style="margin:4px 0 0 18px">' +
                r.warnings.map(function (w) { return '<li>' + esc(w) + '</li>'; }).join('') + '</ul></div>');
        }
        parts.push('<div style="margin:8px 0"><strong>' + esc(t('contextopt.preview.summary', 'Сводка')) + ':</strong> ' +
            esc(previewStateText(summary.state)) +
            (summary.wouldSchedule ? ' · ' + esc(t('contextopt.preview.summary_schedule', 'будет запрошена в фоне')) : '') +
            (summary.wouldFit ? ' · ' + esc(t('contextopt.preview.summary_fit', 'помещается в бюджет')) : '') +
            '</div>');
        if (summary.hash) {
            parts.push('<div style="font-size:var(--font-size-xs);color:var(--text-muted)">' +
                esc(t('contextopt.preview.summary_hash', 'хеш префикса')) + ': <code>' + esc(summary.hash) + '</code></div>');
        }
        if (summary.header) {
            parts.push('<pre style="white-space:pre-wrap;max-height:120px;overflow:auto;font-size:var(--font-size-xs)">' + esc(summary.header) + '</pre>');
        }
        if (summary.text) {
            parts.push('<div><strong>' + esc(t('contextopt.preview.summary_text', 'Текст кешированной сводки')) + ':</strong></div>' +
                '<pre style="white-space:pre-wrap;max-height:240px;overflow:auto;font-size:var(--font-size-xs)">' + esc(summary.text) + '</pre>');
        }
        if (Array.isArray(r.droppedMessages) && r.droppedMessages.length) {
            parts.push('<details style="margin-top:8px"><summary>' + esc(t('contextopt.preview.dropped_messages', 'Выброшенные сообщения')) + ' (' + r.droppedMessages.length + ')</summary>' +
                '<pre style="white-space:pre-wrap;max-height:300px;overflow:auto;font-size:var(--font-size-xs)">' + esc(prettyJson(r.droppedMessages)) + '</pre></details>');
        }
        if (r.resultBody) {
            parts.push('<details style="margin-top:6px"><summary>' + esc(t('contextopt.preview.result_body', 'Тело после trim')) + '</summary>' +
                '<pre style="white-space:pre-wrap;max-height:300px;overflow:auto;font-size:var(--font-size-xs)">' + esc(prettyJson(r.resultBody)) + '</pre></details>');
        }
        if (r.summaryBody) {
            parts.push('<details style="margin-top:6px"><summary>' + esc(t('contextopt.preview.summary_body', 'Тело после применения сводки')) + '</summary>' +
                '<pre style="white-space:pre-wrap;max-height:300px;overflow:auto;font-size:var(--font-size-xs)">' + esc(prettyJson(r.summaryBody)) + '</pre></details>');
        }
        return '<div class="contextopt-preview-result" style="margin-top:10px">' + parts.join('') + '</div>';
    }

    function previewHtml(admin) {
        if (!admin) return '';
        var sessions = state.sessions || [];
        var sessionOptions = '<option value="">' + esc(t('contextopt.preview.no_session', '— без привязки —')) + '</option>' +
            sessions.map(function (s) {
                return '<option value="' + esc(s.id) + '"' +
                    (state.previewSessionId === s.id ? ' selected' : '') + '>' +
                    esc(s.id + ' · ' + (s.model || '') + ' · ' + summaryStateText(s.summaryState)) + '</option>';
            }).join('');
        var message = state.previewMessage
            ? '<div style="color:var(--text-muted);font-size:var(--font-size-sm);margin:4px 0">' + esc(state.previewMessage) + '</div>' : '';
        var error = state.previewError
            ? '<div role="alert" style="color:var(--danger,#f85149);font-size:var(--font-size-sm);margin:4px 0">' +
              esc(t('contextopt.preview.failed', 'Предпросмотр не удался: {error}', { error: state.previewError })) + '</div>' : '';
        return '<div class="contextopt-preview" style="margin-top:16px;border-top:1px solid var(--border-color,#333);padding-top:10px">' +
            '<h5 class="settings-subheader" style="margin-top:0">' + esc(t('contextopt.preview.title', 'Предпросмотр (dry-run)')) + '</h5>' +
            '<p style="color:var(--text-muted);font-size:var(--font-size-xs)">' +
            esc(t('contextopt.preview.hint', 'Ничего не сохраняет и не меняет live-сессии. Использует текущие значения формы; план считается даже при mode=off, а wouldApply показывает, применилось бы это сейчас.')) + '</p>' +
            '<div style="display:grid;grid-template-columns:repeat(auto-fit,minmax(220px,1fr));gap:10px">' +
            '<label class="form-group"><span class="form-label">' + esc(t('contextopt.preview.session', 'Сессия (для кеша сводки)')) + '</span>' +
            '<select id="coPreviewSession" class="form-control">' + sessionOptions + '</select></label>' +
            '<label class="form-group"><span class="form-label">' + esc(t('contextopt.preview.window', 'Окно, токенов (0 = из конфига/тела)')) + '</span>' +
            '<input type="number" step="1" id="coPreviewWindow" class="form-control" value="' + esc(state.previewWindow || '') + '"></label>' +
            '<label class="form-group"><span class="form-label">' + esc(t('contextopt.preview.client', 'Клиент (для auto/deny)')) + '</span>' +
            '<input type="text" id="coPreviewClient" class="form-control" value="' + esc(state.previewClient || '') + '" autocomplete="off"></label>' +
            '</div>' +
            '<label class="form-group"><span class="form-label">' + esc(t('contextopt.preview.body', 'Тело запроса (JSON)')) + '</span>' +
            '<textarea id="coPreviewBody" class="form-control" rows="5" spellcheck="false" placeholder="' +
            esc(t('contextopt.preview.body_placeholder', '{"model":"...","messages":[...]}')) + '">' + esc(state.previewBody || '') + '</textarea></label>' +
            '<div style="display:flex;gap:8px;align-items:center;flex-wrap:wrap">' +
            '<button type="button" class="btn btn-secondary" data-co-action="preview">' + esc(t('contextopt.preview.run', 'Предпросмотр')) + '</button>' +
            '</div>' + message + error + previewResultHtml() + '</div>';
    }

    function formHtml(snap, admin, message, messageKind) {
        var cfg = (snap && snap.config) || {};
        var disabled = !admin;
        var notice = '';
        if (snap && snap.stage === 'C0') {
            notice = '<div class="contextopt-c0-notice" style="margin:8px 0 12px;padding:10px 12px;border-radius:8px;background:rgba(59,130,246,0.10);border:1px solid rgba(59,130,246,0.35)">' +
                esc(t('contextopt.c0_notice', 'C0: здесь сохраняются и показываются настройки; изменение тела запросов появится в следующем этапе (C1).')) + '</div>';
        } else if (snap && snap.stage === 'C1') {
            notice = '<div class="contextopt-c1-notice" style="margin:8px 0 12px;padding:10px 12px;border-radius:8px;background:rgba(59,130,246,0.10);border:1px solid rgba(59,130,246,0.35)">' +
                esc(t('contextopt.c1_notice', 'C1: детерминированная обрезка и shadow-план подключены. Сводка/hybrid и выделенный исполнитель (C2) ещё не реализованы.')) + '</div>';
        } else if (snap && snap.stage === 'C2') {
            notice = '<div class="contextopt-c2-notice" style="margin:8px 0 12px;padding:10px 12px;border-radius:8px;background:rgba(59,130,246,0.10);border:1px solid rgba(59,130,246,0.35)">' +
                esc(t('contextopt.c2_notice', 'C2: работают trim/hybrid, async-сводка, dedicated-исполнитель с fallback на same_backend, keepRelevance, TTL/LRU сессий и лимит сжатий. Сводка выполняется только в фоне и не задерживает ответ; для администратора доступен dry-run предпросмотр.')) + '</div>';
        } else if (snap && snap.stage === 'C3') {
            notice = '<div class="contextopt-c3-notice" style="margin:8px 0 12px;padding:10px 12px;border-radius:8px;background:rgba(59,130,246,0.10);border:1px solid rgba(59,130,246,0.35)">' +
                esc(t('contextopt.c3_notice', 'C3: trim выбирает жертвы по релевантности (слова/4-граммы), свежести, роли и размеру; при self-compaction клиента (заголовок, маркер или сокращение истории) оптимизатор уступает и выключает auto для клиента до TTL. Работают C2-сводка, dedicated/fallback, TTL/LRU, лимит сжатий и dry-run предпросмотр.')) + '</div>';
        }
        var viewerNote = !admin
            ? '<p style="color:var(--text-muted);font-size:var(--font-size-sm);margin:4px 0 10px">' +
              esc(t('contextopt.viewer_note', 'Только просмотр: изменять параметры может администратор.')) + '</p>'
            : '';
        var messageHtml = message
            ? '<div id="contextoptMessage" class="contextopt-message ' + (messageKind || '') + '" ' +
              'style="margin:8px 0;color:' + (messageKind === 'error' ? 'var(--danger,#f85149)' : 'var(--success,#3fb950)') + '">' + esc(message) + '</div>'
            : '<div id="contextoptMessage" class="contextopt-message"></div>';

        return statusHtml(snap) + notice + runtimeHtml(snap) + viewerNote + messageHtml +
            '<div id="contextOptimizerForm" style="margin-top:8px">' +
            fieldsHtml(cfg, disabled) +
            '<div class="contextopt-actions" style="display:flex;flex-wrap:wrap;gap:8px;margin-top:14px;align-items:center">' +
            '<button type="button" class="btn btn-primary" data-co-action="save" data-admin-only> ' +
            esc(t('contextopt.save', 'Сохранить')) + '</button>' +
            '<button type="button" class="btn btn-secondary" data-co-action="reset" data-admin-only> ' +
            esc(t('contextopt.reset', 'Сбросить к значениям по умолчанию')) + '</button>' +
            '<button type="button" class="btn btn-secondary" data-co-action="reload"> ' +
            esc(t('contextopt.reload', 'Обновить')) + '</button>' +
            '</div></div>' +
            previewHtml(admin) +
            sessionsHtml(admin) +
            warningsHtml(snap) +
            (snap ? '<div style="margin-top:10px">' + auditHtml(snap) + '</div>' : '') +
            helpHtml();
    }

    function unavailableHtml() {
        return '<div class="contextopt-unavailable" role="status" style="padding:10px 12px;border-radius:8px;background:rgba(245,158,11,0.10);border:1px solid rgba(245,158,11,0.45)">' +
            '<strong>' + esc(t('contextopt.unavailable.title', 'Оптимизатор недоступен')) + '</strong>' +
            '<p style="margin:4px 0 0;color:var(--text-muted);font-size:var(--font-size-sm)">' +
            esc(t('contextopt.unavailable.desc', 'Балансер не отдаёт GET /api/v1/context-optimizer. Обновите образ балансера; до этого настройки оптимизатора недоступны.')) +
            '</p></div>';
    }

    function render() {
        var root = rootEl();
        if (!root) return false;
        ensureBound(root);
        if (state.unavailable) {
            root.innerHTML = unavailableHtml();
        } else if (state.error && !state.snapshot) {
            root.innerHTML = '<div class="contextopt-error" role="alert" style="color:var(--danger,#f85149)">' +
                esc(t('contextopt.load_failed', 'Не удалось загрузить настройки: {error}', { error: state.error })) +
                '</div>';
        } else if (state.snapshot) {
            var admin = isAdmin();
            root.innerHTML = formHtml(state.snapshot, admin, state.message, state.messageKind);
        } else {
            root.innerHTML = '<p style="color:var(--text-muted);font-size:var(--font-size-sm);margin:0">' +
                esc(t('contextopt.loading', 'Загрузка настроек оптимизатора…')) + '</p>';
        }
        try {
            if (window.SettingsUI && typeof window.SettingsUI.reapplyAccordionHeights === 'function') {
                window.SettingsUI.reapplyAccordionHeights();
            }
        } catch (e) { /* высоты — не повод не показать форму */ }
        return true;
    }

    function setMessage(text, kind) {
        state.message = text || '';
        state.messageKind = kind || '';
        var el = (typeof document !== 'undefined' && document.getElementById)
            ? document.getElementById('contextoptMessage') : null;
        if (el) {
            el.textContent = state.message;
            el.style.color = state.messageKind === 'error'
                ? 'var(--danger,#f85149)' : 'var(--success,#3fb950)';
        }
    }

    function readValue(def, el) {
        if (!el) return def.kind === 'csv' ? [] : (def.kind === 'int' ? 0 : '');
        if (def.kind === 'csv') {
            return String(el.value || '').split(',').map(function (s) { return s.trim(); })
                .filter(function (s) { return s !== ''; });
        }
        if (def.kind === 'int') {
            var n = parseInt(el.value, 10);
            return isFinite(n) ? n : 0;
        }
        return String(el.value || '').trim();
    }

    function collectConfig() {
        var cfg = {};
        var root = rootEl();
        if (!root) return cfg;
        Object.keys(FIELD_DEFS).forEach(function (name) {
            var el = root.querySelector('[data-co-field="' + name + '"]');
            cfg[name] = readValue(FIELD_DEFS[name], el);
        });
        return cfg;
    }

    function syncBusy() {
        var root = rootEl();
        if (!root) return;
        Array.prototype.forEach.call(root.querySelectorAll('[data-co-action]'), function (btn) {
            btn.disabled = !!state.busy;
        });
    }

    function refreshSessions() {
        var client = api();
        if (!client || typeof client.sessions !== 'function') {
            state.sessions = [];
            state.sessionsError = '';
            return Promise.resolve();
        }
        return client.sessions().then(function (resp) {
            state.sessions = (resp && Array.isArray(resp.sessions)) ? resp.sessions : [];
            state.sessionsError = '';
            if (state.previewSessionId && !state.sessions.some(function (s) { return s.id === state.previewSessionId; })) {
                state.previewSessionId = '';
            }
        }).catch(function (err) {
            state.sessionsError = errorText(err);
        });
    }

    function load(force) {
        var root = rootEl();
        if (!root) return Promise.resolve(false);
        var client = api();
        if (!client || typeof client.get !== 'function') {
            state.unavailable = true;
            render();
            return Promise.resolve(false);
        }
        if (state.busy) return Promise.resolve(false);
        if (state.dirty && !force) return Promise.resolve(false);
        state.busy = true;
        state.unavailable = false;
        if (!state.snapshot) render();
        return client.get().then(function (snap) {
            state.snapshot = snap;
            state.loaded = true;
            state.error = '';
            state.dirty = false;
            state.message = '';
            state.messageKind = '';
            state.previewResult = null;
            state.previewError = '';
            state.previewMessage = '';
            return refreshSessions().then(function () {
                state.busy = false;
                render();
                return true;
            });
        }).catch(function (err) {
            state.busy = false;
            state.error = errorText(err);
            if (state.snapshot) {
                setMessage(t('contextopt.load_failed', 'Не удалось загрузить настройки: {error}', { error: state.error }), 'error');
            } else {
                render();
            }
            return false;
        });
    }

    function save() {
        if (state.busy) return Promise.resolve(false);
        var client = api();
        if (!client || typeof client.save !== 'function') {
            setMessage(t('contextopt.unavailable.title', 'Оптимизатор недоступен'), 'error');
            return Promise.resolve(false);
        }
        var cfg = collectConfig();
        state.busy = true;
        syncBusy();
        return client.save(cfg).then(function (resp) {
            state.busy = false;
            var snap = resp && resp.config ? resp.config : resp;
            state.snapshot = snap;
            state.dirty = false;
            state.error = '';
            state.message = t('contextopt.saved', 'Настройки сохранены');
            state.messageKind = 'ok';
            state.previewResult = null;
            state.previewError = '';
            state.previewMessage = '';
            return refreshSessions().then(function () {
                render();
                return true;
            });
        }).catch(function (err) {
            state.busy = false;
            state.error = errorText(err);
            syncBusy();
            setMessage(t('contextopt.save_failed', 'Не сохранено: {error}', { error: state.error }), 'error');
            return false;
        });
    }

    function reset() {
        if (state.busy) return Promise.resolve(false);
        var client = api();
        if (!client || typeof client.reset !== 'function') {
            setMessage(t('contextopt.unavailable.title', 'Оптимизатор недоступен'), 'error');
            return Promise.resolve(false);
        }
        var question = t('contextopt.reset_confirm',
            'Сбросить все параметры оптимизатора к значениям по умолчанию? Это также выключит его (mode=off).');
        if (typeof window.confirm === 'function' && !window.confirm(question)) {
            return Promise.resolve(false);
        }
        state.busy = true;
        syncBusy();
        return client.reset().then(function (resp) {
            state.busy = false;
            var snap = resp && resp.config ? resp.config : resp;
            state.snapshot = snap;
            state.dirty = false;
            state.error = '';
            state.message = t('contextopt.reset_done', 'Сброшено к значениям по умолчанию; режим off');
            state.messageKind = 'ok';
            state.previewResult = null;
            state.previewError = '';
            state.previewMessage = '';
            return refreshSessions().then(function () {
                render();
                return true;
            });
        }).catch(function (err) {
            state.busy = false;
            state.error = errorText(err);
            syncBusy();
            setMessage(t('contextopt.reset_failed', 'Не удалось сбросить: {error}', { error: state.error }), 'error');
            return false;
        });
    }

    function preview() {
        if (state.busy) return Promise.resolve(false);
        var client = api();
        if (!client || typeof client.preview !== 'function') {
            setMessage(t('contextopt.unavailable.title', 'Оптимизатор недоступен'), 'error');
            return Promise.resolve(false);
        }
        var root = rootEl();
        var bodyEl = root ? root.querySelector('#coPreviewBody') : null;
        var sessionEl = root ? root.querySelector('#coPreviewSession') : null;
        var windowEl = root ? root.querySelector('#coPreviewWindow') : null;
        var clientEl = root ? root.querySelector('#coPreviewClient') : null;
        if (bodyEl) state.previewBody = bodyEl.value || '';
        if (sessionEl) state.previewSessionId = sessionEl.value || '';
        if (windowEl) state.previewWindow = windowEl.value || '';
        if (clientEl) state.previewClient = clientEl.value || '';
        var raw = String(state.previewBody || '').trim();
        state.previewResult = null;
        state.previewError = '';
        if (!raw) {
            state.previewError = t('contextopt.preview.empty_body', 'Вставьте JSON тела запроса');
            render();
            return Promise.resolve(false);
        }
        var parsed;
        try {
            parsed = JSON.parse(raw);
        } catch (e) {
            state.previewError = t('contextopt.preview.bad_json', 'Тело запроса — не JSON: {error}', { error: e.message });
            render();
            return Promise.resolve(false);
        }
        var win = parseInt(state.previewWindow, 10);
        if (!isFinite(win) || win < 0) win = 0;
        var payload = {
            body: parsed,
            window: win,
            client: String(state.previewClient || '').trim(),
            sessionId: String(state.previewSessionId || '').trim(),
            config: collectConfig()
        };
        state.busy = true;
        state.previewMessage = t('contextopt.preview.running', 'Считаю…');
        syncBusy();
        return client.preview(payload).then(function (resp) {
            state.busy = false;
            state.previewResult = resp;
            state.previewMessage = '';
            state.previewError = '';
            render();
            return true;
        }).catch(function (err) {
            state.busy = false;
            state.previewMessage = '';
            state.previewError = errorText(err);
            render();
            return false;
        });
    }

    function clearSessions() {
        if (state.busy) return Promise.resolve(false);
        var client = api();
        if (!client || typeof client.clearSessions !== 'function') {
            setMessage(t('contextopt.unavailable.title', 'Оптимизатор недоступен'), 'error');
            return Promise.resolve(false);
        }
        var question = t('contextopt.sessions.clear_confirm',
            'Закрыть все сессии оптимизатора в памяти? Текст переписки/сводок при этом удаляется.');
        if (typeof window.confirm === 'function' && !window.confirm(question)) {
            return Promise.resolve(false);
        }
        state.busy = true;
        syncBusy();
        return client.clearSessions().then(function () {
            state.busy = false;
            state.message = t('contextopt.sessions.cleared', 'Сессии оптимизатора закрыты');
            state.messageKind = 'ok';
            return refreshSessions().then(function () { render(); return true; });
        }).catch(function (err) {
            state.busy = false;
            state.error = errorText(err);
            syncBusy();
            setMessage(t('contextopt.sessions.clear_failed', 'Не удалось очистить сессии: {error}', { error: state.error }), 'error');
            return false;
        });
    }

    function deleteSession(id) {
        if (state.busy || !id) return Promise.resolve(false);
        var client = api();
        if (!client || typeof client.deleteSession !== 'function') {
            setMessage(t('contextopt.unavailable.title', 'Оптимизатор недоступен'), 'error');
            return Promise.resolve(false);
        }
        var question = t('contextopt.sessions.close_confirm', 'Закрыть сессию {id}?', { id: id });
        if (typeof window.confirm === 'function' && !window.confirm(question)) {
            return Promise.resolve(false);
        }
        state.busy = true;
        syncBusy();
        return client.deleteSession(id).then(function () {
            state.busy = false;
            state.message = t('contextopt.sessions.closed', 'Сессия закрыта');
            state.messageKind = 'ok';
            return refreshSessions().then(function () { render(); return true; });
        }).catch(function (err) {
            state.busy = false;
            state.error = errorText(err);
            syncBusy();
            setMessage(t('contextopt.sessions.close_failed', 'Не удалось закрыть сессию: {error}', { error: state.error }), 'error');
            return false;
        });
    }

    function ensureBound(root) {
        if (!root || root.__contextOptimizerBound) return;
        root.__contextOptimizerBound = true;
        root.addEventListener('click', function (ev) {
            var target = ev.target;
            while (target && target !== root) {
                if (target.getAttribute && target.getAttribute('data-co-session-delete')) {
                    deleteSession(target.getAttribute('data-co-session-delete'));
                    return;
                }
                if (target.getAttribute && target.getAttribute('data-co-action')) {
                    var action = target.getAttribute('data-co-action');
                    if (action === 'save') save();
                    else if (action === 'reset') reset();
                    else if (action === 'clear-sessions') clearSessions();
                    else if (action === 'preview') preview();
                    else if (action === 'reload') {
                        if (!state.dirty || (typeof window.confirm === 'function' &&
                            window.confirm(t('contextopt.discard_confirm', 'Отменить несохранённые изменения и перечитать настройки?')))) {
                            load(true);
                        }
                    }
                    return;
                }
                target = target.parentNode;
            }
        });
        root.addEventListener('input', function (ev) {
            if (ev.target && ev.target.getAttribute && ev.target.getAttribute('data-co-field')) {
                state.dirty = true;
            }
        });
        root.addEventListener('change', function (ev) {
            if (ev.target && ev.target.getAttribute && ev.target.getAttribute('data-co-field')) {
                state.dirty = true;
            }
        });
    }

    if (typeof window !== 'undefined') {
        window.ContextOptimizer = {
            load: load,
            render: render,
            save: save,
            reset: reset,
            preview: preview,
            collectConfig: collectConfig,
            _state: state
        };
    }
})();
