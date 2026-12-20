/**
 * unimate-page.js - R903 (2026-12-16): страница «Анимация».
 *
 * ЧТО ДЕЛАЕТ. Показывает unimateworker'ы (тип unimate), их движки и модели,
 * риги-активы (загрузка, разметка, превью, удаление), форму генерации с
 * пресетами промптов и список заданий с прогрессом, отменой и ссылками на
 * артефакты. Все вызовы идут только на /api/v1/unimate/* (админ-поверхность
 * балансера): токен воркера подставляет сервер, в браузере его нет.
 *
 * ГЕЙТ. Пункт меню и страница видны, только когда в кластере есть хотя бы один
 * бэкенд типа unimate. Проверка повторяется при смене hash, по клику на пункт
 * меню и раз в 15 с. Если активная страница исчезла вместе с последним
 * бэкендом - переход на дашборд с уведомлением.
 */
(function () {
    'use strict';

    var PAGE = 'unimate-page';
    var NAV = '.nav-item[data-page="unimate"]';
    var PRESETS = [
        'An object walks forward.',
        'An object runs forward.',
        'An object stands still, shifting weight.',
        'An object waves with the right arm.',
        'An object works with both hands.',
        'An object kicks with the right leg.'
    ];
    var JOB_STATUS_FALLBACK = {
        queued: 'в очереди',
        running: 'выполняется',
        done: 'готово',
        failed: 'ошибка',
        cancelled: 'отменено'
    };
    var ASSET_STATUS_FALLBACK = {
        uploaded: 'загружен',
        preprocessed: 'размечен',
        failed: 'ошибка',
        preprocessing: 'размечается'
    };
    var ENGINE_STATUS_FALLBACK = {
        ready: 'готов',
        unreachable: 'не отвечает',
        disabled: 'выключен'
    };

    // R909 follow-up: выбранные backend/model/asset — UI-состояние страницы
    // «Анимация». Храним в общем UIState, чтобы F5 возвращал тот же выбор.
    function unimateUIState() {
        return (typeof window !== 'undefined' && window.UIState) || null;
    }

    function readUnimateString(key, fallback) {
        var ui = unimateUIState();
        if (!ui || typeof ui.getString !== 'function') return fallback;
        try { return String(ui.getString(key, fallback) || ''); } catch (e) { return fallback; }
    }

    function writeUnimateString(key, value) {
        var ui = unimateUIState();
        if (!ui || typeof ui.setString !== 'function') return;
        try { ui.setString(key, String(value === undefined || value === null ? '' : value)); } catch (e) { /* ignore */ }
    }

    function saveUnimateSelections() {
        writeUnimateString('unimate.selectedBackend', state.selectedBackend || '');
        writeUnimateString('unimate.selectedModel', state.selectedModel || '');
        writeUnimateString('unimate.selectedAsset', state.selectedAsset || '');
    }

    var state = {
        backends: [],
        selectedBackend: readUnimateString('unimate.selectedBackend', ''),
        caps: null,
        engines: null,
        assets: [],
        jobs: [],
        loadedBackend: '',
        visible: false,
        busyAssets: {},
        selectedAsset: readUnimateString('unimate.selectedAsset', ''),
        selectedModel: readUnimateString('unimate.selectedModel', ''),
        jobsTimer: null,
        gateTimer: null
    };

    function byId(id) { return document.getElementById(id); }
    function nav() { return document.querySelector(NAV); }
    function page() { return byId(PAGE); }

    function onPage() {
        var p = page();
        return !!(p && p.classList && p.classList.contains('active'));
    }

    function headers() {
        if (window.Api && typeof window.Api.getAuthHeaders === 'function') {
            return window.Api.getAuthHeaders();
        }
        return {};
    }

    function interpolate(text, params) {
        if (!params) return text;
        return String(text).replace(/\{(\w+)\}/g, function (m, k) {
            return Object.prototype.hasOwnProperty.call(params, k) ? String(params[k]) : m;
        });
    }

    function t(key, fallback, params) {
        var v = '';
        try {
            if (window.I18N && typeof window.I18N.t === 'function') {
                v = window.I18N.t(key, params);
            }
        } catch (e) { v = ''; }
        if (v && v !== key) return v;
        return interpolate(fallback == null ? key : fallback, params);
    }

    function escapeHTML(s) {
        return String(s == null ? '' : s).replace(/[&<>"']/g, function (c) {
            return { '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' }[c];
        });
    }

    function readResponse(r) {
        return r.text().then(function (body) {
            var data = null;
            try { data = body ? JSON.parse(body) : null; } catch (e) { data = null; }
            if (!r.ok) {
                var err = new Error((data && data.error && (data.error.message || data.error)) || ('HTTP ' + r.status));
                if (data && data.error && typeof data.error === 'object') {
                    err.code = data.error.code || '';
                    err.hint = data.error.hint || '';
                }
                err.status = r.status;
                throw err;
            }
            return data;
        });
    }

    function fetchJSON(url, opts) {
        var init = Object.assign({ credentials: 'same-origin', headers: headers() }, opts || {});
        return fetch(url, init).then(readResponse);
    }

    function withBackend(path) {
        if (!state.selectedBackend) return path;
        return path + (path.indexOf('?') >= 0 ? '&' : '?') + 'backend=' + encodeURIComponent(state.selectedBackend);
    }

    function assetFileUrl(id, name) {
        return withBackend('/api/v1/unimate/assets/' + encodeURIComponent(id) + '/files/' + encodeURIComponent(name));
    }

    function artifactUrl(jobId, name) {
        return withBackend('/api/v1/unimate/artifacts/' + encodeURIComponent(jobId) + '/' + encodeURIComponent(name));
    }

    // ------------------------------------------------------------------
    // Чистые помощники (экспортируются для node-тестов без DOM)
    // ------------------------------------------------------------------

    function formatBytes(n) {
        n = Number(n) || 0;
        if (n < 1024) return n + ' B';
        var units = ['KB', 'MB', 'GB', 'TB'];
        var i = -1;
        do { n = n / 1024; i++; } while (n >= 1024 && i < units.length - 1);
        return (n >= 10 ? n.toFixed(0) : n.toFixed(1)) + ' ' + units[i];
    }

    function formatDurationMs(ms) {
        if (ms === null || ms === undefined || ms === '') return '';
        var n = Number(ms);
        if (!isFinite(n) || n < 0) return '';
        if (n < 1000) return n + ' ms';
        return (n / 1000).toFixed(1) + ' s';
    }

    function statusClass(status) {
        var s = String(status || '').toLowerCase().replace(/[^a-z0-9_-]/g, '');
        if (!s) s = 'unknown';
        return 'unimate-status unimate-status-' + s;
    }

    function isActiveStatus(status) {
        var s = String(status || '').toLowerCase();
        return s === 'queued' || s === 'running';
    }

    function promptPresets() {
        return PRESETS.slice();
    }

    function modelOptions(caps) {
        var out = [];
        var engines = (caps && caps.engines) || [];
        engines.forEach(function (e) {
            e = e || {};
            var models = e.models || [];
            var disabled = String(e.status || '') === 'disabled';
            models.forEach(function (m) {
                m = m || {};
                if (!m.id) return;
                var install = m.install || {};
                out.push({
                    value: String(e.id || '') + '/' + String(m.id),
                    engine: String(e.id || ''),
                    model: String(m.id),
                    label: String(e.id || '') + ' / ' + String(m.id),
                    formats: (m.formats && m.formats.length) ? m.formats.slice() : ['glb'],
                    vramMb: Number(m.vramEstimateMb || 0),
                    maxFrames: Number(m.maxFrames || m.frames || 0),
                    fps: Number(m.fps || 0),
                    license: String(m.license || ''),
                    default: !!m.default,
                    disabled: disabled,
                    installReady: install.ready !== false,
                    installReason: String(install.reason || ''),
                    hasSource: !!m.source
                });
            });
        });
        return out;
    }

    function assetOptions(assets) {
        return (assets || []).filter(function (a) {
            return a && a.status === 'preprocessed';
        }).map(function (a) {
            return {
                value: String(a.id || ''),
                label: String(a.name || a.id || '') + ' (' + String(a.joints || 0) + ')',
                name: String(a.name || a.id || ''),
                joints: Number(a.joints || 0),
                facePair: String(a.facePair || '')
            };
        });
    }

    function jobArtifactName(job, format) {
        var arts = (job && job.artifacts) || [];
        if (!format) return arts.length ? String(arts[0].name || '') : '';
        var want = String(format).toLowerCase();
        for (var i = 0; i < arts.length; i++) {
            var a = arts[i] || {};
            var f = String(a.format || '').toLowerCase();
            if (f === want) return String(a.name || '');
            var name = String(a.name || '');
            if (!f && name.toLowerCase().slice(-want.length - 1) === ('.' + want)) return name;
        }
        return '';
    }

    function backendOptions(backends) {
        return (backends || []).map(function (b) {
            b = b || {};
            var host = b.host ? String(b.host) + ':' + (b.unimatePort || '') : '';
            var status = String(b.status || '');
            return {
                id: String(b.id || ''),
                label: String(b.id || '') + (host ? ' (' + host + ')' : '') + ' - ' + (status || '?'),
                host: host,
                status: status,
                healthy: status.toLowerCase() === 'healthy',
                unimatePort: Number(b.unimatePort || 0)
            };
        });
    }

    function selectBackend(backends, wanted, serverSelected) {
        var opts = backendOptions(backends);
        if (!opts.length) return '';
        var i;
        for (i = 0; i < opts.length; i++) if (opts[i].id === wanted) return wanted;
        for (i = 0; i < opts.length; i++) if (opts[i].healthy) return opts[i].id;
        for (i = 0; i < opts.length; i++) if (opts[i].id === serverSelected) return serverSelected;
        return opts[0].id;
    }

    // ------------------------------------------------------------------
    // Сообщения и видимость
    // ------------------------------------------------------------------

    function setMessage(id, text, kind) {
        var box = byId(id);
        if (!box) return;
        if (!text) {
            box.hidden = true;
            box.textContent = '';
            box.className = 'unimate-message';
            return;
        }
        box.hidden = false;
        box.className = 'unimate-message' + (kind === 'error' ? ' is-error' : (kind === 'ok' ? ' is-ok' : ''));
        box.textContent = text;
    }

    function toast(text, type) {
        try {
            if (typeof window.showToast === 'function') window.showToast(text, type || 'info');
        } catch (e) { /* уведомление не критично */ }
    }

    function errText(err) {
        if (!err) return '';
        var msg = err.message || String(err);
        if (err.code) msg = err.code + ': ' + msg;
        if (err.hint) msg += ' - ' + err.hint;
        return msg;
    }

    function setVisible(visible) {
        var n = nav();
        if (n) n.style.display = visible ? '' : 'none';
        var p = page();
        if (p) p.style.display = visible ? '' : 'none';
        state.visible = !!visible;
        if (window.NavGroups && typeof window.NavGroups.sync === 'function') window.NavGroups.sync();
    }

    function leaveToDashboard() {
        toast(t('unimate.gate.gone', 'Бэкенд unimate пропал - открыт дашборд'), 'warning');
        // R680: app.js публикует switchPage в window.App.ui; window.ui.curr.../
        // switchPage в боевых файлах не читаем (у старого ui этих полей не было).
        if (window.App && window.App.ui && typeof window.App.ui.switchPage === 'function') {
            window.App.ui.switchPage('dashboard');
        } else {
            window.location.hash = '#dashboard';
        }
    }

    // ------------------------------------------------------------------
    // Отрисовка
    // ------------------------------------------------------------------

    function renderPresets() {
        var box = byId('unimatePromptPresets');
        if (!box) return;
        box.innerHTML = promptPresets().map(function (p) {
            return '<button type="button" class="unimate-chip" data-unimate-preset="' +
                escapeHTML(p) + '">' + escapeHTML(p) + '</button>';
        }).join('');
    }

    function renderPromptCounter() {
        var ta = byId('unimateJobPrompt');
        var box = byId('unimatePromptCounter');
        if (!box) return;
        var max = 300;
        if (state.caps && state.caps.limits && state.caps.limits.maxPromptChars) {
            max = Number(state.caps.limits.maxPromptChars) || 300;
        }
        if (ta && ta.maxLength !== max) ta.maxLength = max;
        var n = ta ? Array.from(String(ta.value || '')).length : 0;
        box.textContent = t('unimate.prompt.counter', '{n} / {max}', { n: n, max: max });
        box.className = 'form-hint' + (n > max ? ' unimate-warning' : '');
    }

    function renderBackends(backends) {
        var box = byId('unimateBackends');
        if (!box) return;
        if (!backends || !backends.length) {
            box.innerHTML = '<div class="unimate-empty">' + escapeHTML(t('unimate.backends.empty', 'Нет unimate-бэкендов')) + '</div>';
            return;
        }
        box.innerHTML = backends.map(function (b) {
            var sel = String(b.id || '') === state.selectedBackend ? ' <strong>' + escapeHTML(t('unimate.backend.selected', 'выбран')) + '</strong>' : '';
            return '<div class="unimate-backend-row">' +
                '<strong>' + escapeHTML(b.id) + '</strong>' +
                '<span class="unimate-mono">' + escapeHTML(b.host) + ':' + escapeHTML(b.unimatePort) + '</span>' +
                '<span class="' + statusClass(b.status) + '">' + escapeHTML(t('unimate.status.' + String(b.status || '').toLowerCase(), b.status || '?')) + '</span>' +
                sel + '</div>';
        }).join('');
    }

    function renderBackendSelect(backends) {
        var row = byId('unimateBackendRow');
        var sel = byId('unimateBackendSelect');
        if (!sel) return;
        var opts = backendOptions(backends);
        if (row) row.style.display = opts.length ? '' : 'none';
        if (!opts.length) { sel.innerHTML = ''; return; }
        sel.innerHTML = opts.map(function (o) {
            return '<option value="' + escapeHTML(o.id) + '">' + escapeHTML(o.label) + '</option>';
        }).join('');
        sel.value = state.selectedBackend;
        if (sel.value !== state.selectedBackend && opts.length) {
            state.selectedBackend = opts[0].id;
            sel.value = state.selectedBackend;
            writeUnimateString('unimate.selectedBackend', state.selectedBackend);
        }
    }

    function renderEngines(data) {
        var box = byId('unimateEngines');
        if (!box) return;
        var engines = (data && data.engines) || [];
        if (!engines.length) {
            box.innerHTML = '<div class="unimate-empty">' + escapeHTML(t('unimate.engines.empty', 'Движки не объявлены')) + '</div>';
            return;
        }
        box.innerHTML = engines.map(function (e) {
            e = e || {};
            var status = String(e.status || '');
            var label = t('unimate.engine.status.' + status, ENGINE_STATUS_FALLBACK[status] || status || '?');
            var models = (e.models || []).map(function (m) { return m && m.id ? m.id : ''; }).filter(Boolean).join(', ');
            var stats = e.stats || {};
            var meta = [];
            if (e.endpoint) meta.push('<span class="unimate-mono">' + escapeHTML(e.endpoint) + '</span>');
            if (models) meta.push('<span>' + escapeHTML(models) + '</span>');
            meta.push('<span>' + escapeHTML(t('unimate.engine.stats', 'runs {runs}, failed {failed}, avg {avg} ms', {
                runs: Number(stats.runs || 0), failed: Number(stats.failed || 0), avg: Number(stats.avgMs || 0)
            })) + '</span>');
            if (stats.lastErrorCode) meta.push('<span>' + escapeHTML(t('unimate.engine.lastError', 'last error: {code}', { code: stats.lastErrorCode })) + '</span>');
            if (e.healthError) meta.push('<span class="unimate-error">' + escapeHTML(e.healthError) + '</span>');
            var actions = '';
            if (e.lifecycle) {
                actions = '<div class="unimate-engine-actions">' +
                    '<button type="button" class="btn btn-secondary btn-sm" data-unimate-engine-op="load" data-engine-id="' +
                    escapeHTML(e.id) + '">' + escapeHTML(t('unimate.engine.load', 'Загрузить модель')) + '</button>' +
                    '<button type="button" class="btn btn-secondary btn-sm" data-unimate-engine-op="unload" data-engine-id="' +
                    escapeHTML(e.id) + '">' + escapeHTML(t('unimate.engine.unload', 'Выгрузить')) + '</button>' +
                    '</div>';
            } else if (status !== 'disabled') {
                actions = '<span class="unimate-small-muted">' + escapeHTML(t('unimate.engine.lazy', 'грузит чекпойнт лениво')) + '</span>';
            }
            return '<div class="unimate-engine-row">' +
                '<div><strong>' + escapeHTML(e.id) + '</strong> <span class="' + statusClass(status) + '">' + escapeHTML(label) + '</span></div>' +
                '<div class="unimate-engine-meta">' + meta.join('') + '</div>' + actions + '</div>';
        }).join('');
    }

    function modelLicenseHTML(license) {
        if (!license) return '<span class="unimate-small-muted">' + escapeHTML(t('unimate.model.license.unknown', 'не указана')) + '</span>';
        var low = license.toLowerCase();
        var cls = low.indexOf('by-nc') >= 0 || low.indexOf('noncommercial') >= 0 ? 'unimate-license-badge' : 'unimate-status unimate-status-info';
        return '<span class="' + cls + '">' + escapeHTML(license) + '</span>';
    }

    function renderModels(caps) {
        var box = byId('unimateModels');
        if (!box) return;
        var opts = modelOptions(caps);
        if (!opts.length) {
            box.innerHTML = '<div class="unimate-empty">' + escapeHTML(t('unimate.models.empty', 'Модели не объявлены')) + '</div>';
            return;
        }
        var rows = opts.map(function (o) {
            var flags = '';
            if (o.disabled) flags += ' <span class="' + statusClass('disabled') + '">' + escapeHTML(t('unimate.engine.disabled', 'выключен')) + '</span>';
            if (!o.installReady) {
                flags += ' <span class="' + statusClass('failed') + '" title="' + escapeHTML(o.installReason) + '">' +
                    escapeHTML(t('unimate.model.install.missing', 'веса не установлены')) + '</span>';
            } else if (o.hasSource) {
                flags += ' <span class="' + statusClass('ready') + '">' + escapeHTML(t('unimate.model.install.ready', 'веса готовы')) + '</span>';
            }
            return '<tr>' +
                '<td><span class="unimate-mono">' + escapeHTML(o.model) + '</span><div class="unimate-small-muted">' + escapeHTML(o.engine) + '</div></td>' +
                '<td>' + escapeHTML(t('unimate.model.vram', 'VRAM: {mb} MB', { mb: o.vramMb })) + '</td>' +
                '<td>' + (o.maxFrames ? escapeHTML(String(o.maxFrames)) + ' / ' + escapeHTML(String(o.fps || 0)) + ' fps' : '-') + '</td>' +
                '<td>' + escapeHTML(o.formats.join(', ')) + '</td>' +
                '<td><span class="unimate-small-muted">' + escapeHTML(t('unimate.model.license', 'Лицензия')) + ':</span> ' +
                modelLicenseHTML(o.license) + flags + '</td>' +
                '</tr>';
        }).join('');
        box.innerHTML = '<div class="unimate-table-wrap"><table class="unimate-table">' +
            '<thead><tr><th>' + escapeHTML(t('unimate.models.model', 'Модель')) + '</th>' +
            '<th>' + escapeHTML(t('unimate.models.vram', 'VRAM')) + '</th>' +
            '<th>' + escapeHTML(t('unimate.models.frames', 'Кадры')) + '</th>' +
            '<th>' + escapeHTML(t('unimate.models.formats', 'Форматы')) + '</th>' +
            '<th>' + escapeHTML(t('unimate.models.license', 'Лицензия и веса')) + '</th></tr></thead>' +
            '<tbody>' + rows + '</tbody></table></div>';
    }

    function fillModelSelect(caps) {
        var sel = byId('unimateJobModel');
        if (!sel) return;
        var beforeModel = state.selectedModel;
        var opts = modelOptions(caps);
        if (!opts.length) {
            sel.innerHTML = '<option value="">' + escapeHTML(t('unimate.models.empty', 'Модели не объявлены')) + '</option>';
            state.selectedModel = '';
            if (beforeModel !== '') saveUnimateSelections();
            return;
        }
        sel.innerHTML = opts.map(function (o) {
            return '<option value="' + escapeHTML(o.value) + '"' + (o.disabled ? ' disabled' : '') + '>' +
                escapeHTML(o.label) + (o.disabled ? ' - ' + escapeHTML(t('unimate.engine.disabled', 'выключен')) : '') + '</option>';
        }).join('');
        var chosen = '';
        opts.forEach(function (o) { if (o.value === state.selectedModel && !o.disabled) chosen = o.value; });
        if (!chosen) {
            opts.forEach(function (o) { if (!chosen && !o.disabled && o.default) chosen = o.value; });
        }
        if (!chosen) {
            opts.forEach(function (o) { if (!chosen && !o.disabled) chosen = o.value; });
        }
        if (!chosen) chosen = opts[0].value;
        state.selectedModel = chosen;
        sel.value = chosen;
        if (beforeModel !== chosen) saveUnimateSelections();
    }

    function fillAssetSelect() {
        var sel = byId('unimateJobAsset');
        if (!sel) return;
        var beforeAsset = state.selectedAsset;
        var opts = assetOptions(state.assets);
        if (!opts.length) {
            sel.innerHTML = '<option value="">' + escapeHTML(t('unimate.generate.noAssets', 'Нет размеченных ригов - загрузите и размечьте риг')) + '</option>';
            state.selectedAsset = '';
            if (beforeAsset !== '') saveUnimateSelections();
            return;
        }
        sel.innerHTML = opts.map(function (o) {
            return '<option value="' + escapeHTML(o.value) + '">' + escapeHTML(o.label) + '</option>';
        }).join('');
        var exists = false;
        opts.forEach(function (o) { if (o.value === state.selectedAsset) exists = true; });
        if (!exists) state.selectedAsset = opts[0].value;
        sel.value = state.selectedAsset;
        if (beforeAsset !== state.selectedAsset) saveUnimateSelections();
    }

    // cssAttrValue — экранирование значения для CSS-селектора в кавычках.
    function cssAttrValue(value) {
        return String(value).replace(/\\/g, '\\\\').replace(/"/g, '\\"').replace(/[\n\r\f]/g, ' ');
    }

    // focusSelectorInCard — селектор сфокусированного элемента внутри карточки.
    // При keyed-обновлении меняется innerHTML только изменившейся карточки;
    // без восстановления фокуса его кнопка отмены/ссылка скачивания терялась бы
    // на каждом poll прогресса.
    function focusSelectorInCard(node) {
        var active = null;
        try { active = (typeof document !== 'undefined') ? document.activeElement : null; } catch (e) { active = null; }
        if (!active || active === node || !node || typeof node.contains !== 'function' || !node.contains(active)) return '';
        var action = (typeof active.getAttribute === 'function') ? active.getAttribute('data-unimate-action') : null;
        if (action) return '[data-unimate-action="' + cssAttrValue(action) + '"]';
        if (String(active.tagName || '').toUpperCase() === 'A') {
            var href = (typeof active.getAttribute === 'function') ? active.getAttribute('href') : null;
            if (href) return 'a[href="' + cssAttrValue(href) + '"]';
        }
        if (active.id) return '[id="' + cssAttrValue(active.id) + '"]';
        return '';
    }

    function restoreCardFocus(node, selector) {
        if (!selector || !node || typeof node.querySelector !== 'function') return;
        var target = null;
        try { target = node.querySelector(selector); } catch (e) { target = null; }
        if (!target || typeof target.focus !== 'function') return;
        try { target.focus({ preventScroll: true }); } catch (e) {
            try { target.focus(); } catch (e2) { /* старый браузер без options */ }
        }
    }

    // syncKeyedCards — keyed по data-атрибуту обновление списка карточек.
    // Узлы неизменённых сущностей не пересоздаются; меняется только HTML
    // изменившейся карточки, порядок поддерживается insertBefore. Фокус
    // внутри изменённой карточки восстанавливается на тот же тип контрола
    // (кнопка отмены, ссылка скачивания).
    function syncKeyedCards(container, items, keyOf, htmlOf, className, dataAttr) {
        var old = {};
        var i;
        for (i = container.children.length - 1; i >= 0; i--) {
            var ch = container.children[i];
            var k = (ch && typeof ch.getAttribute === 'function') ? (ch.getAttribute(dataAttr) || '') : '';
            if (k) old[k] = ch;
            else if (ch && ch.parentNode === container) container.removeChild(ch);
        }
        for (i = 0; i < items.length; i++) {
            var item = items[i] || {};
            var key = String(keyOf(item) || '');
            if (!key) key = 'idx:' + i;
            var node = old[key];
            if (!node) {
                node = document.createElement('div');
                node.className = className;
                if (typeof node.setAttribute === 'function') node.setAttribute(dataAttr, key);
            }
            var html = htmlOf(item);
            if (node.__unimateKeyedHtml !== html) {
                var focusSelector = focusSelectorInCard(node);
                node.innerHTML = html;
                node.__unimateKeyedHtml = html;
                restoreCardFocus(node, focusSelector);
            }
            if (container.children[i] !== node) container.insertBefore(node, container.children[i] || null);
            delete old[key];
        }
        Object.keys(old).forEach(function (k) {
            var n = old[k];
            if (n && n.parentNode === container) container.removeChild(n);
        });
    }

    function assetCardHtml(a) {
        var status = String(a.status || '');
        var label = t('unimate.asset.status.' + status, ASSET_STATUS_FALLBACK[status] || status || '?');
        var preview = '';
        if (a.files && a.files.preview) {
            preview = '<img class="unimate-asset-preview" src="' + escapeHTML(assetFileUrl(a.id, a.files.preview)) +
                '" alt="' + escapeHTML(t('unimate.asset.previewAlt', 'Превью рига')) + '">';
        } else {
            preview = '<div class="unimate-asset-preview-placeholder">' + escapeHTML(t('unimate.asset.noPreview', 'Превью появится после разметки')) + '</div>';
        }
        var meta = '<div class="unimate-asset-meta">' +
            '<span class="' + statusClass(status) + '">' + escapeHTML(label) + '</span>' +
            '<span>' + escapeHTML(String(a.format || '')) + '</span>' +
            '<span>' + escapeHTML(t('unimate.asset.joints', 'суставов: {n}', { n: Number(a.joints || 0) })) + '</span>' +
            (a.facePair ? '<span>' + escapeHTML(t('unimate.asset.facePair', 'facing: {pair}', { pair: a.facePair })) + '</span>' : '') +
            (a.bytes ? '<span>' + escapeHTML(formatBytes(a.bytes)) + '</span>' : '') +
            '</div>';
        var warn = Number(a.joints || 0) > 70
            ? '<div class="unimate-warning">' + escapeHTML(t('unimate.asset.jointWarning', 'UniMate обучен на <=70 суставах; упростите риг')) + '</div>'
            : '';
        var err = a.error
            ? '<div class="unimate-error">' + escapeHTML((a.error.code ? a.error.code + ': ' : '') + (a.error.message || '')) + '</div>'
            : '';
        var busy = !!state.busyAssets[a.id] || status === 'preprocessing';
        var preLabel = busy
            ? t('unimate.asset.preprocessing', 'Разметка...')
            : t('unimate.asset.preprocess', 'Разметить');
        var actions = '<div class="unimate-asset-actions">' +
            '<button type="button" class="btn btn-primary btn-sm" data-unimate-action="preprocess" data-asset-id="' +
            escapeHTML(a.id) + '"' + (busy ? ' disabled' : '') + '>' + escapeHTML(preLabel) + '</button>' +
            '<button type="button" class="btn btn-secondary btn-sm" data-unimate-action="delete" data-asset-id="' +
            escapeHTML(a.id) + '"' + (status === 'preprocessing' ? ' disabled' : '') + '>' +
            escapeHTML(t('unimate.asset.delete', 'Удалить')) + '</button></div>';
        return preview +
            '<div class="unimate-asset-head"><strong>' + escapeHTML(a.name || a.id) +
            '</strong><span class="unimate-mono">' + escapeHTML(a.id) + '</span></div>' +
            meta + warn + err + actions;
    }

    function renderAssets(assets) {
        var box = byId('unimateAssets');
        if (!box) return;
        if (!assets || !assets.length) {
            box.innerHTML = '<div class="unimate-empty">' + escapeHTML(t('unimate.asset.empty', 'Ригов пока нет. Загрузите GLB, glTF или FBX.')) + '</div>';
            return;
        }
        var list = null;
        for (var i = 0; i < box.children.length; i++) {
            var cls = String((box.children[i] && box.children[i].className) || '');
            if ((' ' + cls + ' ').indexOf(' unimate-asset-list ') !== -1) { list = box.children[i]; break; }
        }
        if (!list) {
            box.innerHTML = '';
            list = document.createElement('div');
            list.className = 'unimate-asset-list';
            box.appendChild(list);
        }
        for (i = box.children.length - 1; i >= 0; i--) {
            if (box.children[i] !== list) box.removeChild(box.children[i]);
        }
        syncKeyedCards(list, assets, function (a) { return String((a && a.id) || ''); }, assetCardHtml,
            'unimate-asset-card', 'data-asset-id');
    }

    function artifactLabel(a) {
        var f = String((a && a.format) || '').toLowerCase();
        if (f === 'glb') return t('unimate.artifact.glb', 'Скачать GLB');
        if (f === 'fbx') return t('unimate.artifact.fbx', 'Скачать FBX');
        if (f === 'png') return t('unimate.artifact.preview', 'Скачать превью PNG');
        return String((a && a.name) || f);
    }

    function jobGlbArtifacts(job) {
        return ((job && job.artifacts) || []).filter(function (a) {
            if (!a || !a.name) return false;
            var f = String(a.format || '').toLowerCase();
            return f === 'glb' || (!f && /\.glb$/i.test(String(a.name)));
        });
    }

    function openJobViewer(jobId) {
        var job = null;
        for (var i = 0; i < state.jobs.length; i++) {
            if (String((state.jobs[i] && state.jobs[i].id) || '') === String(jobId)) { job = state.jobs[i]; break; }
        }
        var glbs = jobGlbArtifacts(job);
        if (!glbs.length) return;
        if (!window.UnimateViewer || typeof window.UnimateViewer.openJob !== 'function') {
            setMessage('unimateJobMessage', t('unimate.viewer.unavailable', '3D-просмотр недоступен: библиотека не загружена'), 'error');
            return;
        }
        window.UnimateViewer.openJob(String(jobId), glbs, t('unimate.viewer.title', 'Просмотр анимации'));
    }

    function jobCardHtml(j) {
        var status = String(j.status || '');
        var statusText = t('unimate.job.status.' + status, JOB_STATUS_FALLBACK[status] || status || '?');
        var progress = Math.max(0, Math.min(100, Number(j.progress || 0)));
        var stage = String(j.stage || '');
        var stageText = stage ? t('unimate.stage.' + stage, stage) : '';
        var arts = (j.artifacts || []).map(function (a) {
            var name = String((a && a.name) || '');
            if (!name) return '';
            return '<a class="unimate-artifact-link" href="' + escapeHTML(artifactUrl(j.id, name)) +
                '" download>' + escapeHTML(artifactLabel(a)) + ' <span class="unimate-small-muted">(' +
                escapeHTML(formatBytes(a && a.bytes)) + ')</span></a>';
        }).join('');
        var png = null;
        (j.artifacts || []).forEach(function (a) { if (!png && a && a.format === 'png') png = a; });
        var preview = png ? '<img class="unimate-artifact-preview" loading="lazy" src="' +
            escapeHTML(artifactUrl(j.id, png.name)) + '" alt="' + escapeHTML(t('unimate.artifact.previewAlt', 'Статичное превью задания')) + '">' : '';
        var err = j.error
            ? '<div class="unimate-error">' + escapeHTML((j.error.code ? j.error.code + ': ' : '') + (j.error.message || '')) + '</div>'
            : '';
        var cancel = isActiveStatus(status)
            ? '<button type="button" class="btn btn-secondary btn-sm" data-unimate-action="cancel-job" data-job-id="' +
              escapeHTML(j.id) + '">' + escapeHTML(t('unimate.job.cancel', 'Отменить')) + '</button>'
            : '';
        var glbs = jobGlbArtifacts(j);
        var view = (glbs.length && status === 'done')
            ? '<button type="button" class="btn btn-secondary btn-sm" data-unimate-action="view-job" data-job-id="' +
              escapeHTML(j.id) + '">' + escapeHTML(t('unimate.viewer.open', 'Просмотр')) + '</button>'
            : '';
        var promptText = String(j.prompt || '');
        if (promptText.length > 160) promptText = promptText.slice(0, 157) + '...';
        var modelText = [j.engine, j.model].filter(Boolean).join(' / ');
        var duration = j.durationMs != null ? formatDurationMs(j.durationMs) : '';
        return '<div class="unimate-job-head"><strong class="unimate-mono">' + escapeHTML(String(j.id || '').slice(-12)) +
            '</strong><span class="' + statusClass(status) + '">' + escapeHTML(statusText) + '</span>' +
            (stageText ? '<span class="unimate-small-muted">' + escapeHTML(stageText) + '</span>' : '') +
            (duration ? '<span class="unimate-small-muted">' + escapeHTML(duration) + '</span>' : '') + '</div>' +
            '<div class="unimate-progress" role="progressbar" aria-valuemin="0" aria-valuemax="100" aria-valuenow="' +
            progress + '"><div class="unimate-progress-bar" style="width:' + progress + '%"></div></div>' +
            '<div class="unimate-job-meta">' +
            '<span>' + escapeHTML(t('unimate.job.asset', 'риг: {name}', { name: j.assetName || j.assetId || '-' })) + '</span>' +
            '<span>' + escapeHTML(t('unimate.job.model', 'модель: {name}', { name: modelText || '-' })) + '</span>' +
            '<span>' + escapeHTML(t('unimate.job.progress', 'завершено: {n}%', { n: progress })) + '</span>' +
            '</div>' +
            '<div class="unimate-job-prompt"><span class="unimate-job-prompt-label">' +
            escapeHTML(t('unimate.job.prompt', 'Промпт:')) + '</span>' + escapeHTML(promptText) + '</div>' +
            err +
            (arts || preview ? '<div class="unimate-job-artifacts"><span class="unimate-small-muted">' +
                escapeHTML(t('unimate.job.artifacts', 'Артефакты')) + ':</span>' + preview + arts + '</div>' : '') +
            ((cancel || view) ? '<div class="unimate-job-actions">' + cancel + view + '</div>' : '');
    }

    function renderJobs(jobs) {
        var box = byId('unimateJobs');
        if (!box) return;
        if (!jobs || !jobs.length) {
            box.innerHTML = '<div class="unimate-empty">' + escapeHTML(t('unimate.jobs.empty', 'Заданий пока нет')) +
                '<div class="form-hint">' + escapeHTML(t('unimate.jobs.emptyHint', 'Загрузите и разметьте риг, затем запустите генерацию.')) + '</div></div>';
            return;
        }
        syncKeyedCards(box, jobs, function (j) { return String((j && j.id) || ''); }, jobCardHtml,
            'unimate-job', 'data-job-id');
    }

    // ------------------------------------------------------------------
    // Загрузка данных
    // ------------------------------------------------------------------

    function refreshCapabilities() {
        if (!state.selectedBackend) return Promise.resolve(null);
        return fetchJSON(withBackend('/api/v1/unimate/capabilities')).then(function (caps) {
            state.caps = caps || {};
            renderModels(state.caps);
            fillModelSelect(state.caps);
            renderPromptCounter();
            var src = byId('unimateCapsSource');
            if (src) src.textContent = t('unimate.source', 'Источник каталога: {src}', { src: String((state.caps && state.caps.source) || '-') });
            setMessage('unimatePageMessage', '', '');
            return state.caps;
        }).catch(function (err) {
            state.caps = null;
            renderModels(null);
            fillModelSelect(null);
            var src = byId('unimateCapsSource');
            if (src) src.textContent = '';
            setMessage('unimatePageMessage', t('unimate.error.capabilities', 'Не удалось получить capabilities: {err}', { err: errText(err) }), 'error');
            return null;
        });
    }

    function refreshEngines() {
        if (!state.selectedBackend) return Promise.resolve(null);
        return fetchJSON(withBackend('/api/v1/unimate/engines')).then(function (data) {
            state.engines = data || { engines: [] };
            renderEngines(state.engines);
            setMessage('unimateEngineMessage', '', '');
            return state.engines;
        }).catch(function (err) {
            state.engines = null;
            setMessage('unimateEngineMessage', t('unimate.error.engines', 'Не удалось получить движки: {err}', { err: errText(err) }), 'error');
            return null;
        });
    }

    function refreshAssets() {
        if (!state.selectedBackend) return Promise.resolve([]);
        return fetchJSON(withBackend('/api/v1/unimate/assets')).then(function (data) {
            state.assets = (data && data.assets) || [];
            renderAssets(state.assets);
            fillAssetSelect();
            setMessage('unimateAssetMessage', '', '');
            return state.assets;
        }).catch(function (err) {
            state.assets = [];
            renderAssets([]);
            fillAssetSelect();
            setMessage('unimateAssetMessage', t('unimate.error.assets', 'Не удалось получить риги: {err}', { err: errText(err) }), 'error');
            return [];
        });
    }

    function refreshJobs() {
        if (!state.selectedBackend) return Promise.resolve([]);
        return fetchJSON(withBackend('/api/v1/unimate/jobs')).then(function (data) {
            state.jobs = (data && data.jobs) || [];
            renderJobs(state.jobs);
            return state.jobs;
        }).catch(function (err) {
            state.jobs = [];
            var box = byId('unimateJobs');
            if (box) {
                box.innerHTML = '<div class="unimate-error">' + escapeHTML(t('unimate.error.jobs', 'Не удалось получить задания: {err}', { err: errText(err) })) + '</div>';
            }
            return [];
        });
    }

    function scheduleJobsPoll() {
        if (state.jobsTimer) {
            window.clearTimeout(state.jobsTimer);
            state.jobsTimer = null;
        }
        if (!onPage() || !state.selectedBackend) return;
        var active = state.jobs.some(function (j) { return isActiveStatus(j && j.status); });
        if (!active) return;
        state.jobsTimer = window.setTimeout(function () {
            state.jobsTimer = null;
            if (!onPage()) return;
            refreshJobs().then(scheduleJobsPoll);
        }, 2500);
    }

    function loadBackendData() {
        var backend = state.selectedBackend;
        if (!backend) return Promise.resolve();
        state.loadedBackend = backend;
        state.caps = null;
        state.engines = null;
        state.assets = [];
        state.jobs = [];
        return Promise.all([
            refreshCapabilities(),
            refreshEngines(),
            refreshAssets(),
            refreshJobs()
        ]).then(function () {
            scheduleJobsPoll();
        });
    }

    function ensureData() {
        if (!onPage() || !state.selectedBackend) return;
        if (!state.caps || state.loadedBackend !== state.selectedBackend) {
            loadBackendData();
            return;
        }
        scheduleJobsPoll();
    }

    // ------------------------------------------------------------------
    // Действия
    // ------------------------------------------------------------------

    function gate() {
        return fetchJSON('/api/v1/unimate/backends').then(function (data) {
            var backends = (data && data.backends) || [];
            state.backends = backends;
            var sel = selectBackend(backends, state.selectedBackend, data && data.selected);
            var changed = sel !== state.selectedBackend;
            state.selectedBackend = sel;
            if (changed) writeUnimateString('unimate.selectedBackend', state.selectedBackend);
            setVisible(backends.length > 0);
            renderBackends(backends);
            renderBackendSelect(backends);
            if (!backends.length) {
                if (onPage()) leaveToDashboard();
                return backends;
            }
            if (onPage()) {
                if (changed || !state.caps || state.loadedBackend !== sel) loadBackendData();
                else scheduleJobsPoll();
            }
            return backends;
        }).catch(function () {
            state.backends = [];
            setVisible(false);
            renderBackends([]);
            if (onPage()) leaveToDashboard();
            return [];
        });
    }

    function onBackendChange() {
        var sel = byId('unimateBackendSelect');
        if (!sel) return;
        state.selectedBackend = sel.value || '';
        state.caps = null;
        state.engines = null;
        state.assets = [];
        state.jobs = [];
        state.selectedModel = '';
        state.selectedAsset = '';
        state.loadedBackend = '';
        saveUnimateSelections();
        renderBackends(state.backends);
        loadBackendData();
    }

    function uploadAsset(ev) {
        if (ev) ev.preventDefault();
        var input = byId('unimateAssetFile');
        var file = input && input.files && input.files[0];
        if (!file) {
            setMessage('unimateAssetMessage', t('unimate.error.chooseFile', 'Выберите файл рига .glb, .gltf или .fbx'), 'error');
            return;
        }
        if (!/\.(glb|gltf|fbx)$/i.test(file.name || '')) {
            setMessage('unimateAssetMessage', t('unimate.error.badExtension', 'Нужен файл .glb, .gltf или .fbx'), 'error');
            return;
        }
        var btn = byId('unimateUploadBtn');
        if (btn) btn.disabled = true;
        var fd = new FormData();
        fd.append('file', file, file.name);
        // Api.getAuthHeaders() всегда кладёт Content-Type: application/json (для
        // JSON-рук). С FormData его нужно убрать, иначе браузер не подставит
        // multipart boundary и воркер ответит 400 bad_upload.
        var uploadHeaders = headers();
        try {
            delete uploadHeaders['Content-Type'];
            delete uploadHeaders['content-type'];
        } catch (e) { /* заголовки могут быть заморожены — тогда копируем */ }
        if (uploadHeaders && uploadHeaders['Content-Type']) {
            uploadHeaders = Object.assign({}, uploadHeaders);
            delete uploadHeaders['Content-Type'];
        }
        fetch(withBackend('/api/v1/unimate/assets'), {
            method: 'POST',
            credentials: 'same-origin',
            headers: uploadHeaders,
            body: fd
        }).then(readResponse).then(function (card) {
            if (input) input.value = '';
            setMessage('unimateAssetMessage', t('unimate.asset.uploaded', 'Риг загружен: {name}', { name: (card && (card.name || card.id)) || '' }), 'ok');
            toast(t('unimate.asset.uploaded', 'Риг загружен: {name}', { name: (card && (card.name || card.id)) || '' }), 'success');
            return refreshAssets();
        }).catch(function (err) {
            setMessage('unimateAssetMessage', t('unimate.error.uploadFailed', 'Не удалось загрузить риг: {err}', { err: errText(err) }), 'error');
        }).then(function () {
            if (btn) btn.disabled = false;
        });
    }

    function preprocessAsset(id) {
        if (!id || state.busyAssets[id]) return;
        state.busyAssets[id] = true;
        renderAssets(state.assets);
        setMessage('unimateAssetMessage', t('unimate.asset.preprocessing', 'Разметка...'), '');
        fetchJSON(withBackend('/api/v1/unimate/assets/' + encodeURIComponent(id) + '/preprocess'), {
            method: 'POST',
            headers: Object.assign({ 'Content-Type': 'application/json' }, headers()),
            body: '{}'
        }).then(function (card) {
            if (card && card.status === 'failed') {
                setMessage('unimateAssetMessage', t('unimate.asset.preprocessFailed', 'Разметка не удалась: {err}', {
                    err: ((card.error && card.error.code) ? card.error.code + ': ' : '') + ((card.error && card.error.message) || '')
                }), 'error');
            } else {
                setMessage('unimateAssetMessage', t('unimate.asset.preprocessed', 'Риг размечен: {name}', {
                    name: (card && (card.name || card.id)) || id
                }), 'ok');
            }
            return refreshAssets();
        }).catch(function (err) {
            setMessage('unimateAssetMessage', t('unimate.error.preprocessFailed', 'Не удалось разметить риг: {err}', { err: errText(err) }), 'error');
        }).then(function () {
            delete state.busyAssets[id];
            renderAssets(state.assets);
            fillAssetSelect();
        });
    }

    function deleteAsset(id) {
        if (!id) return;
        if (!window.confirm(t('unimate.asset.confirmDelete', 'Удалить риг {id} и его файлы?', { id: id }))) return;
        fetchJSON(withBackend('/api/v1/unimate/assets/' + encodeURIComponent(id)), {
            method: 'DELETE',
            headers: headers()
        }).then(function () {
            setMessage('unimateAssetMessage', t('unimate.asset.deleted', 'Риг удалён: {id}', { id: id }), 'ok');
            return refreshAssets();
        }).catch(function (err) {
            setMessage('unimateAssetMessage', t('unimate.error.deleteFailed', 'Не удалось удалить риг: {err}', { err: errText(err) }), 'error');
        });
    }

    function engineAction(engineId, op) {
        if (!engineId || (op !== 'load' && op !== 'unload')) return;
        setMessage('unimateEngineMessage', t('unimate.engine.working', 'Операция {op} для {id}...', { op: op, id: engineId }), '');
        fetchJSON(withBackend('/api/v1/unimate/engines/' + encodeURIComponent(engineId) + '/' + op), {
            method: 'POST',
            headers: Object.assign({ 'Content-Type': 'application/json' }, headers()),
            body: '{}'
        }).then(function () {
            setMessage('unimateEngineMessage', t('unimate.engine.done', 'Готово: {op} {id}', { op: op, id: engineId }), 'ok');
            return refreshEngines();
        }).catch(function (err) {
            setMessage('unimateEngineMessage', t('unimate.error.engineAction', 'Операция не удалась: {err}', { err: errText(err) }), 'error');
        });
    }

    function cancelJob(id) {
        if (!id) return;
        if (!window.confirm(t('unimate.job.confirmCancel', 'Отменить задание {id}?', { id: id }))) return;
        fetchJSON(withBackend('/api/v1/unimate/jobs/' + encodeURIComponent(id)), {
            method: 'DELETE',
            headers: headers()
        }).then(function () {
            toast(t('unimate.job.cancelRequested', 'Отмена запрошена'), 'info');
            return refreshJobs();
        }).then(scheduleJobsPoll).catch(function (err) {
            toast(t('unimate.error.cancelFailed', 'Отмена не удалась: {err}', { err: errText(err) }), 'error');
        });
    }

    function submitJob(ev) {
        if (ev) ev.preventDefault();
        setMessage('unimateJobMessage', '', '');
        var assetSel = byId('unimateJobAsset');
        var assetId = assetSel ? assetSel.value : '';
        var modelSel = byId('unimateJobModel');
        var model = modelSel ? modelSel.value : '';
        var promptEl = byId('unimateJobPrompt');
        var prompt = promptEl ? String(promptEl.value || '').trim() : '';
        var formatSel = byId('unimateJobFormat');
        var format = formatSel ? formatSel.value : 'glb';
        var repsEl = byId('unimateJobRepetitions');
        var reps = repsEl ? parseInt(repsEl.value, 10) : 1;
        var seedEl = byId('unimateJobSeed');
        var seed = seedEl && seedEl.value !== '' ? parseInt(seedEl.value, 10) : 0;
        var cfgEl = byId('unimateJobCfgScale');
        var cfg = cfgEl ? parseFloat(cfgEl.value) : 3;
        var maxPrompt = 300;
        if (state.caps && state.caps.limits && state.caps.limits.maxPromptChars) {
            maxPrompt = Number(state.caps.limits.maxPromptChars) || 300;
        }
        if (!assetId) {
            setMessage('unimateJobMessage', t('unimate.error.assetRequired', 'Сначала загрузите и разметьте риг'), 'error');
            return;
        }
        if (!prompt) {
            setMessage('unimateJobMessage', t('unimate.error.promptRequired', 'Введите промпт'), 'error');
            return;
        }
        if (Array.from(prompt).length > maxPrompt) {
            setMessage('unimateJobMessage', t('unimate.error.promptTooLong', 'Промпт длиннее {max} символов', { max: maxPrompt }), 'error');
            return;
        }
        if (!isFinite(reps) || reps < 1 || reps > 4) {
            setMessage('unimateJobMessage', t('unimate.error.repetitions', 'Репликаций должно быть от 1 до 4'), 'error');
            return;
        }
        if (!isFinite(seed)) {
            setMessage('unimateJobMessage', t('unimate.error.seed', 'Seed должен быть целым числом'), 'error');
            return;
        }
        if (!isFinite(cfg) || cfg < 1 || cfg > 10) {
            setMessage('unimateJobMessage', t('unimate.error.cfgScale', 'CFG scale должен быть от 1 до 10'), 'error');
            return;
        }
        var body = {
            assetId: assetId,
            prompt: prompt,
            format: format,
            numRepetitions: reps,
            seed: seed,
            cfgScale: cfg
        };
        if (model) body.model = model;
        var btn = byId('unimateGenerateBtn');
        if (btn) btn.disabled = true;
        fetchJSON(withBackend('/api/v1/unimate/jobs'), {
            method: 'POST',
            headers: Object.assign({ 'Content-Type': 'application/json' }, headers()),
            body: JSON.stringify(body)
        }).then(function (job) {
            setMessage('unimateJobMessage', t('unimate.job.submitted', 'Задание {id} поставлено', { id: (job && job.id) || '' }), 'ok');
            toast(t('unimate.job.submitted', 'Задание {id} поставлено', { id: (job && job.id) || '' }), 'success');
            return refreshJobs();
        }).then(scheduleJobsPoll).catch(function (err) {
            setMessage('unimateJobMessage', t('unimate.error.jobFailed', 'Задание не поставлено: {err}', { err: errText(err) }), 'error');
        }).then(function () {
            if (btn) btn.disabled = false;
        });
    }

    function refreshJobList() {
        return refreshJobs().then(function (jobs) {
            scheduleJobsPoll();
            return jobs;
        });
    }

    // ------------------------------------------------------------------
    // События и инициализация
    // ------------------------------------------------------------------

    function init() {
        renderPresets();
        renderPromptCounter();

        var uploadForm = byId('unimateUploadForm');
        if (uploadForm) uploadForm.addEventListener('submit', uploadAsset);
        var jobForm = byId('unimateJobForm');
        if (jobForm) jobForm.addEventListener('submit', submitJob);
        var promptEl = byId('unimateJobPrompt');
        if (promptEl) promptEl.addEventListener('input', renderPromptCounter);

        var backendSel = byId('unimateBackendSelect');
        if (backendSel) backendSel.addEventListener('change', onBackendChange);
        var modelSel = byId('unimateJobModel');
        if (modelSel) modelSel.addEventListener('change', function () {
            state.selectedModel = modelSel.value || '';
            saveUnimateSelections();
        });
        var assetSel = byId('unimateJobAsset');
        if (assetSel) assetSel.addEventListener('change', function () {
            state.selectedAsset = assetSel.value || '';
            saveUnimateSelections();
        });

        document.addEventListener('click', function (ev) {
            var tgt = ev.target;
            if (!tgt || !tgt.closest) return;
            var preset = tgt.closest('[data-unimate-preset]');
            if (preset) {
                ev.preventDefault();
                var p = byId('unimateJobPrompt');
                if (p) {
                    p.value = preset.getAttribute('data-unimate-preset') || '';
                    renderPromptCounter();
                    if (typeof p.focus === 'function') p.focus();
                }
                return;
            }
            var act = tgt.closest('[data-unimate-action]');
            if (act) {
                var action = act.getAttribute('data-unimate-action');
                if (action === 'preprocess') preprocessAsset(act.getAttribute('data-asset-id') || '');
                else if (action === 'delete') deleteAsset(act.getAttribute('data-asset-id') || '');
                else if (action === 'cancel-job') cancelJob(act.getAttribute('data-job-id') || '');
                else if (action === 'view-job') openJobViewer(act.getAttribute('data-job-id') || '');
                return;
            }
            var engBtn = tgt.closest('[data-unimate-engine-op]');
            if (engBtn) {
                engineAction(engBtn.getAttribute('data-engine-id') || '', engBtn.getAttribute('data-unimate-engine-op') || '');
            }
        });

        var navEl = nav();
        if (navEl) {
            navEl.addEventListener('click', function () {
                window.setTimeout(function () {
                    gate();
                }, 0);
            });
        }

        if (window.DataRefresh && typeof window.DataRefresh.register === 'function') {
            window.DataRefresh.register('unimate', function () {
                return gate().then(function () {
                    if (onPage() && state.selectedBackend) loadBackendData();
                });
            });
        }

        gate();
        window.setInterval(gate, 15000);
        window.addEventListener('hashchange', function () { gate(); });
        window.addEventListener('popstate', function () { gate(); });
    }

    if (document.readyState === 'loading') {
        document.addEventListener('DOMContentLoaded', init);
    } else {
        init();
    }

    window.UnimatePage = {
        _state: state,
        _saveUIState: saveUnimateSelections,
        gate: gate,
        refreshCapabilities: refreshCapabilities,
        refreshEngines: refreshEngines,
        refreshAssets: refreshAssets,
        refreshJobs: refreshJobs,
        refreshJobList: refreshJobList,
        modelOptions: modelOptions,
        assetOptions: assetOptions,
        promptPresets: promptPresets,
        jobArtifactName: jobArtifactName,
        jobGlbArtifacts: jobGlbArtifacts,
        openJobViewer: openJobViewer,
        artifactUrl: artifactUrl,
        statusClass: statusClass,
        isActiveStatus: isActiveStatus,
        formatBytes: formatBytes,
        formatDurationMs: formatDurationMs,
        backendOptions: backendOptions,
        selectBackend: selectBackend,
        renderEngines: renderEngines,
        renderModels: renderModels,
        renderAssets: renderAssets,
        renderJobs: renderJobs
    };
})();
