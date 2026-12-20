/**
 * media-page.js — R-Media (2026-11-25): страница «Медиа» (музыка/3D).
 *
 * ЧТО ДЕЛАЕТ. Список медиа-бэкендов (media_gen), форма задания, опрос статуса,
 * ссылка на артефакт. Все вызовы — через админ-поверхность балансера
 * (/api/v1/media/*): токен воркера подставляет сервер, в браузере его нет.
 *
 * ГЕЙТ. Пункт меню и страница видны только когда в кластере есть хотя бы один
 * media_gen — та же логика, что у Image-моделей (hasImageBackends). Проверка
 * повторяется при смене hash и раз в 15 с: контейнер медиа-воркера можно
 * поднять/остановить, не перезагружая WebUI.
 */
(function () {
    'use strict';

    var PAGE = 'media-page';
    var NAV = '.nav-item[data-page="media"]';

    // R909 follow-up: черновик формы «Медиа» в UIState. Backend/prompt/steps
    // можно вернуть сразу, model/format — только после загрузки capabilities
    // выбранного backend'а, поэтому они ждут в mediaPendingDraft.
    var MEDIA_DRAFT_KEY = 'media.formDraft';
    var MEDIA_DRAFT_FIELDS = ['mediaBackendSelect', 'mediaModel', 'mediaFormat', 'mediaSteps', 'mediaPrompt'];
    var mediaPendingDraft = null;

    function mediaDraftUI() {
        return (typeof window !== 'undefined' && window.UIState) || null;
    }

    function collectMediaDraft() {
        var draft = {};
        MEDIA_DRAFT_FIELDS.forEach(function (id) {
            var el = byId(id);
            if (el && el.value !== undefined) draft[id] = String(el.value);
        });
        return draft;
    }

    function saveMediaDraft() {
        var ui = mediaDraftUI();
        if (!ui || typeof ui.setJSON !== 'function') return;
        try { ui.setJSON(MEDIA_DRAFT_KEY, collectMediaDraft()); } catch (e) { /* UI-state не критичен */ }
    }

    function restoreMediaDraft() {
        var ui = mediaDraftUI();
        if (!ui || typeof ui.getJSON !== 'function') return false;
        var draft = null;
        try { draft = ui.getJSON(MEDIA_DRAFT_KEY, null); } catch (e) { return false; }
        if (!draft || typeof draft !== 'object' || Array.isArray(draft)) return false;
        mediaPendingDraft = draft;
        if (Object.prototype.hasOwnProperty.call(draft, 'mediaBackendSelect')) {
            selectedBackendId = String(draft.mediaBackendSelect || '');
        }
        ['mediaSteps', 'mediaPrompt'].forEach(function (id) {
            if (!Object.prototype.hasOwnProperty.call(draft, id)) return;
            var el = byId(id);
            if (el) el.value = draft[id] === null || draft[id] === undefined ? '' : String(draft[id]);
        });
        return true;
    }

    function applyPendingMediaModel(caps) {
        if (!mediaPendingDraft || !caps) return;
        if (!Object.prototype.hasOwnProperty.call(mediaPendingDraft, 'mediaModel')) return;
        var wanted = String(mediaPendingDraft.mediaModel || '');
        var sel = byId('mediaModel');
        var opts = modelOptions(caps);
        var available = opts.some(function (o) { return o.value === wanted && !o.disabled; });
        if (sel && available) sel.value = wanted;
        delete mediaPendingDraft.mediaModel;
    }

    function applyPendingMediaFormat(caps) {
        if (!mediaPendingDraft || !caps) return;
        if (!Object.prototype.hasOwnProperty.call(mediaPendingDraft, 'mediaFormat')) return;
        var wanted = String(mediaPendingDraft.mediaFormat || '');
        var sel = byId('mediaFormat');
        var modelSel = byId('mediaModel');
        var formats = formatsFor(caps, modelSel ? modelSel.value : '');
        if (sel && formats.indexOf(wanted) !== -1) sel.value = wanted;
        delete mediaPendingDraft.mediaFormat;
    }

    function byId(id) { return document.getElementById(id); }
    function nav() { return document.querySelector(NAV); }
    function page() { return byId(PAGE); }

    function headers() {
        if (window.Api && typeof window.Api.getAuthHeaders === 'function') {
            return window.Api.getAuthHeaders();
        }
        return {};
    }

    function fetchJSON(url, opts) {
        var init = Object.assign({ credentials: 'same-origin', headers: headers() }, opts || {});
        return fetch(url, init).then(function (r) {
            return r.text().then(function (body) {
                var data = null;
                try { data = body ? JSON.parse(body) : null; } catch (e) { data = null; }
                if (!r.ok) {
                    var msg = (data && data.error && (data.error.message || data.error)) || ('HTTP ' + r.status);
                    throw new Error(msg);
                }
                return data;
            });
        });
    }

    function setVisible(visible) {
        var n = nav();
        if (n) n.style.display = visible ? '' : 'none';
        var p = page();
        if (p) p.style.display = visible ? '' : 'none';
        if (window.NavGroups && typeof window.NavGroups.sync === 'function') window.NavGroups.sync();
    }

    // --------------------------------------------------- выбор бэкенда (R852)
    //
    // ДО ЭТОГО страница брала backends[0] для формы, заданий, артефактов и
    // источников весов, хотя балансер поддерживает ?backend= в каждой
    // админ-ручке, а mediaworker'ов может быть несколько. Теперь бэкенд
    // выбирается явно, а capabilities собираются по каждому (агрегат): у разных
    // воркеров разные движки, модели и том с весами.

    function backendOptions(backends) {
        return (backends || []).map(function (b) {
            var host = b.host ? String(b.host) + ':' + (b.mediaPort || '') : '';
            var status = String(b.status || '');
            var healthy = status.toLowerCase() === 'healthy';
            return {
                id: b.id,
                host: host,
                status: status,
                healthy: healthy,
                label: (b.id || '') + (host ? ' (' + host + ')' : '') + ' · ' + (status || '?'),
            };
        });
    }

    function selectBackend(backends, wanted) {
        var opts = backendOptions(backends);
        if (!opts.length) return '';
        for (var i = 0; i < opts.length; i++) {
            if (opts[i].id === wanted) return wanted;
        }
        var healthy = opts.filter(function (o) { return o.healthy; })[0];
        return (healthy || opts[0]).id;
    }

    function selectedBackend(backends) {
        var list = backends || backendsCache || [];
        var id = selectedBackendId || selectBackend(list, '');
        for (var i = 0; i < list.length; i++) {
            if (list[i].id === id) return list[i];
        }
        return list[0] || null;
    }

    function renderBackendSelect(backends) {
        var row = byId('mediaBackendRow');
        var sel = byId('mediaBackendSelect');
        if (!sel) return;
        var opts = backendOptions(backends);
        if (row) row.style.display = opts.length ? '' : 'none';
        if (!opts.length) { sel.innerHTML = ''; return; }
        sel.innerHTML = opts.map(function (o) {
            return '<option value="' + escapeHTML(o.id) + '">' + escapeHTML(o.label) + '</option>';
        }).join('');
        sel.value = selectedBackendId;
        if (sel.value !== selectedBackendId) {
            selectedBackendId = opts[0].id;
            sel.value = selectedBackendId;
        }
    }
    function renderBackends(backends, capsById) {
        var box = byId('mediaBackends');
        if (!box) return;
        if (!backends || !backends.length) {
            box.textContent = t('media.no_backend', 'Нет медиа-бэкендов');
            return;
        }
        var rows = backends.map(function (b) {
            var caps = capsById && capsById[b.id];
            var summary = '';
            if (caps && caps.engines) {
                var models = 0;
                caps.engines.forEach(function (e) { models += (e.models || []).length; });
                summary = t('media.backend_summary',
                    ' · движков: ' + caps.engines.length + ' · моделей: ' + models,
                    { engines: caps.engines.length, models: models });
            } else {
                summary = t('media.backend_caps_unavailable', ' · capabilities недоступны');
            }
            var mark = selectedBackendId === b.id
                ? t('media.backend_selected', ' · <strong>выбран</strong>') : '';
            return '<div class="media-backend-row">' +
                '<strong>' + escapeHTML(b.id) + '</strong> ' +
                '<span style="font-family:monospace">' + escapeHTML(b.host) + ':' + b.mediaPort + '</span> ' +
                '<span class="badge ' + statusBadgeClass(b.status) + '">' + escapeHTML(b.status) + '</span>' +
                '<span class="form-hint">' + summary + mark + '</span>' +
                '</div>';
        });
        box.innerHTML = rows.join('');
    }
    // statusBadgeClass — цвет бейджа по состоянию бэкенда/задания. Классы те же,
    // что использует страница «Модели» (app-models.js), чтобы медиа не жило
    // своей палитрой.
    function statusBadgeClass(state) {
        var s = String(state || '').toLowerCase();
        if (s === 'healthy' || s === 'loaded' || s === 'completed' || s === 'ready') return 'badge-success';
        if (s === 'warning' || s === 'loading' || s === 'running' || s === 'queued' || s === 'canceling') return 'badge-warning';
        if (s === 'unreachable' || s === 'error' || s === 'failed' || s === 'disabled' || s === 'canceled') return 'badge-error';
        return 'badge-info';
    }

    function escapeHTML(s) {
        return String(s == null ? '' : s).replace(/[&<>"']/g, function (c) {
            return { '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' }[c];
        });
    }

    function t(key, fallback, params) {
        var v = (window.I18N && I18N.t) ? I18N.t(key, params) : '';
        // I18N.t отдаёт сам ключ, если перевода нет: показывать литерал
        // «media.no_backend» оператору нельзя — используем русский фолбэк.
        return (v && v !== key) ? v : fallback;
    }

    // ---------------------------------------------------------------------
    // R-Media (2026-11-27): выбор движка и модели.
    //
    // ОТКУДА СПИСОК. `GET /api/v1/media/capabilities` (админ-поверхность: токен
    // воркера подставляет сервер). В ответе — все объявленные движки, включая
    // ВЫКЛЮЧЕННЫЕ (status: "disabled"): оператору нужно видеть, что движок есть,
    // но не поднят, — иначе «почему нет ACE-Step» выясняется по логам.
    //
    // ЧТО УХОДИТ В ЗАДАНИЕ. Значение вида `движок/модель` — рабочая запись поля
    // `model` (media-engines.ru.md §3). Пустой выбор = модель по умолчанию
    // первого подходящего движка, поэтому форма работает и без capabilities.
    // ---------------------------------------------------------------------

    // DEFAULT_FORMATS — какие форматы предложить, пока capabilities не пришли.
    // Те же, что были в разметке до этой правки: форма обязана работать без JS-
    // ответа сервера (и это же состояние видят smoke-тесты страницы).
    var DEFAULT_FORMATS = ['wav', 'glb'];

    // Состояние выбора: подпись последнего показанного списка (чтобы раз в 15 с
    // не сбрасывать выбор оператора) и последние capabilities.
    var lastCapsSignature = '';
    var capsCache = null;
    // Живая проба движков (GET /api/v1/media/engines): ready|unreachable|disabled
    // + текст ошибки. Отдельно от capabilities — проба синхронная и медленнее.
    var healthCache = null;

    /**
     * modelOptions — плоский список моделей из capabilities.
     * @returns {Array<{value:string,engine:string,model:string,formats:string[],
     *                  disabled:boolean,vramMb:number,isDefault:boolean}>}
     *
     * Чистая функция: её проверяет webui/tests/media-page-models.test.js без DOM.
     */
    function modelOptions(caps) {
        var out = [];
        var engines = (caps && caps.engines) || [];
        for (var i = 0; i < engines.length; i++) {
            var e = engines[i] || {};
            var models = e.models || [];
            var engineOff = String(e.status || '') === 'disabled';
            for (var j = 0; j < models.length; j++) {
                var m = models[j] || {};
                if (!m.id) continue;
                out.push({
                    value: String(e.id || '') + '/' + String(m.id),
                    engine: String(e.id || ''),
                    model: String(m.id),
                    formats: (m.formats && m.formats.length) ? m.formats.slice() : DEFAULT_FORMATS.slice(),
                    disabled: engineOff,
                    vramMb: Number(m.vramEstimateMb || 0),
                    isDefault: !!m.default
                });
            }
        }
        return out;
    }

    /** formatsFor — форматы выбранной модели; неизвестный выбор → дефолт. */
    function formatsFor(caps, value) {
        var opts = modelOptions(caps);
        for (var i = 0; i < opts.length; i++) {
            if (opts[i].value === value) {
                return opts[i].formats.slice();
            }
        }
        return DEFAULT_FORMATS.slice();
    }

    /** capsSignature — «изменился ли список движков/моделей/статусов». */
    function capsSignature(caps) {
        var parts = ((caps && caps.engines) || []).map(function (e) {
            var models = (e.models || []).map(function (m) {
                return m.id + ':' + (m.formats || []).join('+');
            }).join(',');
            return (e.id || '') + '=' + (e.status || '') + '[' + models + ']';
        });
        return parts.join(';');
    }

    /**
     * engineHealthMap — разбор GET /api/v1/media/engines в карту «движок → проба».
     *
     * РАЗНИЦА, КОТОРУЮ ЭТО ДАЁТ. `capabilities` знает только «объявлен и
     * выключен». Живая проба добавляет третье состояние — «включён, но не
     * отвечает»: без него оператор видел рабочий движок в списке и искал причину
     * сбоя в задании, а не в недоступном сервисе.
     */
    function engineHealthMap(health) {
        var out = {};
        var list = (health && health.engines) || [];
        for (var i = 0; i < list.length; i++) {
            var e = list[i] || {};
            if (!e.id) continue;
            out[e.id] = {
                status: String(e.status || ''),
                error: String(e.healthError || '')
            };
        }
        return out;
    }

    /** engineStatusNote — пометка движка в списке (пусто = всё в порядке). */
    function engineStatusNote(engineId, disabledInCatalog) {
        var h = engineHealthMap(healthCache)[engineId];
        if (disabledInCatalog) return t('media.engine_disabled', 'выключен');
        if (h && h.status === 'unreachable') return t('media.engine_unreachable', 'не отвечает');
        return '';
    }

    /** healthSignature — «изменилась ли живая проба» (для перерисовки пометок). */
    function healthSignature(health) {
        var list = (health && health.engines) || [];
        return list.map(function (e) {
            return (e && e.id) + '=' + (e && e.status) + ':' + ((e && e.healthError) || '');
        }).join(';');
    }

    /** formatLabel — подпись формата (ключи media.format_* объявлены в ru/en). */
    function formatLabel(fmt) {
        switch (String(fmt)) {
            case 'wav': return t('media.format_wav', 'WAV (музыка)');
            case 'glb': return t('media.format_glb', 'GLB (3D)');
            case 'flac': return t('media.format_flac', 'FLAC (без потерь)');
            case 'mp3': return t('media.format_mp3', 'MP3 (сжатый)');
            default: return String(fmt || '').toUpperCase();
        }
    }

    /**
     * artifactNameFor — имя артефакта задания по формату.
     *
     * ДО ЭТОЙ ПРАВКИ было `format === 'glb' ? output.glb : output.wav`: с
     * форматами ACE-Step (flac/mp3) страница открывала бы несуществующий
     * output.wav и показывала 404 вместо результата.
     *
     * Теперь это только ЗАПАСНОЙ путь: настоящее имя приходит в карточке задания
     * (job.artifacts[].name), и его отдаёт jobArtifactName.
     */
    function artifactNameFor(format) {
        var f = String(format || 'wav').toLowerCase();
        if (f === 'audio') return 'output.wav';
        if (f === 'mesh' || f === '3d') return 'output.glb';
        return 'output.' + f;
    }

    // --- карточка задания: имя/формат артефакта и движок -------------------
    //
    // ЗАЧЕМ ИЗ КАРТОЧКИ, А НЕ ИЗ ФОРМЫ. Движок вправе назвать файл иначе
    // (bridge ACE-Step пишет output.<fmt>, но настоящий движок может положить
    // song.flac). Форма знает только выбранный формат, а карточка — факт.

    /** jobArtifactName — имя файла из карточки задания ('' если ещё нет). */
    function jobArtifactName(job) {
        var arts = (job && job.artifacts) || [];
        return (arts[0] && arts[0].name) ? String(arts[0].name) : '';
    }

    /** jobArtifactFormat — формат артефакта из карточки (нижний регистр). */
    function jobArtifactFormat(job) {
        var arts = (job && job.artifacts) || [];
        return (arts[0] && arts[0].format) ? String(arts[0].format).toLowerCase() : '';
    }

    /** jobEngineName — движок задания из params.engine или из «движок/модель». */
    function jobEngineName(job) {
        var params = (job && job.params) || {};
        if (params.engine) return String(params.engine);
        var model = String((job && job.model) || '');
        var i = model.indexOf('/');
        return i > 0 ? model.slice(0, i) : '';
    }

    /** isAudioFormat — можно ли слушать в браузере (<audio> умеет эти кодеки). */
    function isAudioFormat(fmt) {
        var f = String(fmt || '').toLowerCase();
        return f === 'wav' || f === 'flac' || f === 'mp3' || f === 'audio';
    }

    /** renderModelSelect — собрать <select id="mediaModel"> из capabilities. */
    function renderModelSelect(caps) {
        var sel = byId('mediaModel');
        if (!sel) return;
        var prev = sel.value;
        var opts = modelOptions(caps);
        if (!opts.length) {
            sel.innerHTML = '';
            return;
        }
        // Группы по движку: оператор видит не только модель, но и кто её считает.
        // Выключенный движок остаётся в списке с пометкой и disabled-опциями:
        // «есть, но не поднят» — это информация, а не отсутствие.
        var byEngine = {};
        var order = [];
        opts.forEach(function (o) {
            if (!byEngine[o.engine]) {
                byEngine[o.engine] = { disabled: o.disabled, items: [] };
                order.push(o.engine);
            }
            byEngine[o.engine].items.push(o);
        });
        var html = [];
        order.forEach(function (engineId) {
            var group = byEngine[engineId];
            var note = engineStatusNote(engineId, group.disabled);
            var label = escapeHTML(engineId) + (note ? ' · ' + escapeHTML(note) : '');
            html.push('<optgroup label="' + label + '">');
            group.items.forEach(function (o) {
                html.push('<option value="' + escapeHTML(o.value) + '"' +
                    (o.disabled ? ' disabled' : '') + '>' +
                    escapeHTML(o.model) + '</option>');
            });
            html.push('</optgroup>');
        });
        sel.innerHTML = html.join('');
        // Восстановить выбор, если он ещё существует и доступен; иначе — модель
        // по умолчанию (или первая доступная). Выбор оператора не сбрасывается
        // фоновым обновлением каждые 15 с.
        var stillThere = opts.some(function (o) { return o.value === prev && !o.disabled; });
        if (stillThere) {
            sel.value = prev;
        } else {
            var def = opts.filter(function (o) { return !o.disabled && o.isDefault; })[0] ||
                opts.filter(function (o) { return !o.disabled; })[0];
            sel.value = def ? def.value : '';
        }
    }

    /** refreshFormatOptions — формат ограничен тем, что умеет выбранная модель. */
    function refreshFormatOptions(caps) {
        var sel = byId('mediaFormat');
        if (!sel) return;
        var backendSel = byId('mediaBackendSelect');
        if (backendSel) backendSel.addEventListener('change', onBackendChange);
        var modelSel = byId('mediaModel');
        var formats = formatsFor(caps, modelSel ? modelSel.value : '');
        var prev = sel.value;
        sel.innerHTML = formats.map(function (f) {
            return '<option value="' + escapeHTML(f) + '">' + escapeHTML(formatLabel(f)) + '</option>';
        }).join('');
        if (formats.indexOf(prev) >= 0) {
            sel.value = prev;
        }
    }

    /** renderModelHint — подсказка под списком: движок выключен или оценка VRAM. */
    function renderModelHint(caps) {
        var box = byId('mediaModelHint');
        if (!box) return;
        var opts = modelOptions(caps);
        if (!opts.length) {
            box.textContent = '';
            return;
        }
        var backendSel = byId('mediaBackendSelect');
        if (backendSel) backendSel.addEventListener('change', onBackendChange);
        var modelSel = byId('mediaModel');
        var value = modelSel ? modelSel.value : '';
        var picked = opts.filter(function (o) { return o.value === value; })[0] || null;
        if (picked && picked.disabled) {
            box.textContent = t('media.model_disabled_hint',
                'движок выключен в каталоге: включите его и перезапустите воркер');
            return;
        }
        if (!picked) {
            box.textContent = t('media.no_models', 'у медиа-движка нет объявленных моделей');
            return;
        }
        // Включён, но не отвечает на пробу: это отдельное состояние от
        // «выключен» — сервис должен работать, но не работает.
        var probe = engineHealthMap(healthCache)[picked.engine];
        if (probe && probe.status === 'unreachable') {
            box.textContent = t('media.engine_unreachable_hint',
                'движок не отвечает на health-пробу: {error}',
                { error: probe.error || '—' });
            return;
        }
        if (picked.vramMb > 0) {
            box.textContent = t('media.model_vram', 'оценка VRAM: {mb} МБ', { mb: picked.vramMb });
        } else {
            box.textContent = '';
        }
    }

    // applyCaps — применить возможности ОДНОГО бэкенда к форме.
    function applyCaps(caps) {
        capsCache = caps;
        var sig = capsSignature(caps);
        if (sig !== lastCapsSignature) {
            lastCapsSignature = sig;
            renderModelSelect(caps);
        }
        // Черновик model/format возвращаем после наполнения option'ов и до
        // пересчёта форматов/подсказки, чтобы зависимые поля были согласованы.
        applyPendingMediaModel(caps);
        refreshFormatOptions(caps);
        applyPendingMediaFormat(caps);
        renderModelHint(caps);
    }

    function fetchBackendCaps(id) {
        return fetchJSON('/api/v1/media/capabilities?backend=' + encodeURIComponent(id));
    }

    // fetchAllCaps — агрегат: у каждого бэкенда свои движки и модели, и
    // страница обязана показать их все, а не только первого.
    function fetchAllCaps(backends) {
        var requests = (backends || []).map(function (b) {
            return fetchBackendCaps(b.id).then(function (caps) {
                capsByBackend[b.id] = caps;
                return [b.id, caps];
            }).catch(function () {
                capsByBackend[b.id] = null;
                return [b.id, null];
            });
        });
        return Promise.all(requests).then(function (pairs) {
            var out = {};
            pairs.forEach(function (p) { out[p[0]] = p[1]; });
            return out;
        });
    }

    /**
     * loadCapabilities — обновить список моделей для ВЫБРАННОГО бэкенда.
     */
    function loadCapabilities(backends) {
        var b = selectedBackend(backends);
        if (!b) return Promise.resolve(null);
        return fetchBackendCaps(b.id)
            .then(function (caps) {
                capsByBackend[b.id] = caps;
                applyCaps(caps);
                return loadEngineHealth(b.id);
            })
            .catch(function () { return null; });
    }
    /**
     * loadEngineHealth — GET /api/v1/media/engines (админ-прокси с токеном
     * воркера). Ошибка пробы не должна ломать форму: модели уже показаны.
     */
    function loadEngineHealth(backendID) {
        return fetchJSON('/api/v1/media/engines?backend=' + encodeURIComponent(backendID))
            .then(function (health) {
                var prev = healthSignature(healthCache);
                healthCache = health;
                if (healthSignature(health) !== prev && capsCache) {
                    // Перерисовать пометки движков и подсказку; выбор оператора
                    // renderModelSelect сохраняет (проверка stillThere).
                    renderModelSelect(capsCache);
                    refreshFormatOptions(capsCache);
                    renderModelHint(capsCache);
                }
                return health;
            })
            .catch(function () {
                healthCache = null;
                return null;
            });
    }

    // renderCounters — R-Media (2026-11-27): одна строка счётчиков пула.
    //
    // ЧИСЛА ТЕ ЖЕ, ЧТО В МЕТРИКАХ: сервер отдаёт `requests` из
    // balancer.MediaStatsSnapshot — ровно тот снимок, который лежит в
    // /api/v1/metrics → media.requests и в /api/v1/cluster → media.requests.
    // Здесь он только подписан; второй счётчик страница не заводит.
    //
    // Почему rejected отдельной цифрой: отказ гейта (нет VRAM / карта занята)
    // выглядит как «задание не появилось», и без числа оператор ищет причину в
    // логах воркера, куда запрос вообще не доходил.
    function renderCounters(req) {
        var box = byId('mediaRequests');
        if (!box) return;
        req = req || {};
        var total = req.total || 0;
        var ok = req.ok || 0;
        var failed = req.failed || 0;
        var rejected = req.rejected || 0;
        var fallback = 'Запросы: всего ' + total + ' · успешно ' + ok +
            ' · ошибок ' + failed + ' · отклонено ' + rejected;
        box.textContent = t('media.requests', fallback, {
            total: total, ok: ok, failed: failed, rejected: rejected
        });
    }

    function gate() {
        return fetchJSON('/api/v1/media/backends').then(function (data) {
            var backends = (data && data.backends) || [];
            backendsCache = backends;
            setVisible(backends.length > 0);
            // Выбор сохраняется, если бэкенд ещё жив; иначе — первый здоровый.
            selectedBackendId = selectBackend(backends, selectedBackendId);
            return fetchAllCaps(backends).then(function (capsById) {
                renderBackends(backends, capsById);
                renderBackendSelect(backends);
                renderCounters(data && data.requests);
                // R843: источники весов — у ТОГО ЖЕ бэкенда, что и задания.
                hfBackendId = selectedBackendId;
                if (hfBackendId) refreshHf();
                var caps = capsById[selectedBackendId] || null;
                applyCaps(caps);
                if (selectedBackendId) loadEngineHealth(selectedBackendId);
                return backends;
            });
        }).catch(function () {
            setVisible(false);
            backendsCache = [];
            return [];
        });
    }

    /** onBackendChange — переключить воркера: перечитать его возможности, задания и веса. */
    function onBackendChange() {
        var sel = byId('mediaBackendSelect');
        if (!sel) return;
        selectedBackendId = sel.value || '';
        capsCache = null;
        lastCapsSignature = null;
        healthCache = null;
        hfBackendId = selectedBackendId;
        renderBackends(backendsCache, capsByBackend);
        loadCapabilities(backendsCache);
        refreshHf();
        refreshJobs();
    }
    function pollJob(id, backendId, format) {
        var box = byId('mediaJobStatus');
        var result = byId('mediaResult');
        if (box) box.textContent = t('media.running', 'Выполняется...');
        if (result) result.textContent = '';
        var deadline = Date.now() + 120000;
        function tick() {
            return fetchJSON('/api/v1/media/jobs/' + encodeURIComponent(id) + '?backend=' + encodeURIComponent(backendId))
                .then(function (job) {
                    if (box) box.textContent = (job.state || '') + ' ' + (job.progress || 0) + '%';
                    if (job.state === 'completed') {
                        if (box) box.textContent = t('media.completed', 'Готово');
                        // Имя — из карточки задания (факт), формат — оттуда же:
                        // движок мог назвать файл иначе, чем ждёт форма.
                        var name = jobArtifactName(job) || artifactNameFor(format);
                        var artFormat = jobArtifactFormat(job) || format;
                        var url = '/api/v1/media/artifacts/' + encodeURIComponent(id) + '/' + name +
                            '?backend=' + encodeURIComponent(backendId);
                        if (result) {
                            // Аудио слушаем прямо здесь: до этой правки была
                            // только ссылка, и «послушать песню» означало
                            // скачать файл и найти его в загрузках.
                            var player = isAudioFormat(artFormat)
                                ? '<audio controls preload="none" src="' + url + '" style="width:100%;max-width:520px;display:block;margin-bottom:8px"></audio>'
                                : '';
                            result.innerHTML = player +
                                '<a href="' + url + '" target="_blank" rel="noopener">' +
                                escapeHTML(t('media.download', 'Скачать результат')) + '</a>';
                        }
                        refreshJobs();
                        return;
                    }
                    if (job.state === 'failed' || job.state === 'canceled') {
                        if (box) box.textContent = (job.error || job.state);
                        return;
                    }
                    if (Date.now() > deadline) {
                        if (box) box.textContent = t('media.timeout', 'Долго — смотрите «Задания»');
                        return;
                    }
                    window.setTimeout(tick, 400);
                })
                .catch(function (e) {
                    if (box) box.textContent = e.message;
                });
        }
        return tick();
    }

    function refreshJobs() {
        var box = byId('mediaJobs');
        if (!box) return Promise.resolve();
        return fetchJSON('/api/v1/media/backends').then(function (data) {
            var backends = (data && data.backends) || [];
            if (!backends.length) { box.textContent = ''; return; }
            var b = selectedBackend(backends);
            if (!b) return;
            return fetchJSON('/api/v1/media/jobs?backend=' + encodeURIComponent(b.id)).then(function (list) {
                var jobs = (list && list.jobs) || [];
                if (!jobs.length) {
                    box.textContent = t('media.empty', 'Заданий пока нет');
                    return;
                }
                box.innerHTML = jobs.slice(0, 20).map(function (j) {
                    // Движок/модель — из карточки: оператор видит, ЧЕМ считалось
                    // задание, а не только его состояние.
                    var engine = jobEngineName(j);
                    var model = String(j.model || '');
                    var who = engine ? ' · ' + escapeHTML(engine) : '';
                    if (model) who += ' · ' + escapeHTML(model);
                    var artName = jobArtifactName(j);
                    var link = '';
                    if (j.state === 'completed' && artName) {
                        var artFormat = jobArtifactFormat(j) || '';
                        // Формат в подписи: по нему понятно, слушать или скачивать.
                        who += ' · <span class="badge">' + escapeHTML(artFormat || artName) + '</span>';
                        var url = '/api/v1/media/artifacts/' + encodeURIComponent(j.id) + '/' +
                            encodeURIComponent(artName) + '?backend=' + encodeURIComponent(b.id);
                        link = ' · <a href="' + url + '" target="_blank" rel="noopener">' +
                            escapeHTML(t('media.open', 'открыть')) + '</a>';
                    }
                    return '<div class="media-job-row">' +
                        '<span style="font-family:monospace">' + escapeHTML(j.id) + '</span> ' +
                        '<span class="badge ' + statusBadgeClass(j.state) + '">' + escapeHTML(j.state) + '</span>' +
                        ' ' + (j.progress || 0) + '%' + who + link + '</div>';
                }).join('');
            });
        }).catch(function () { /* админ-API недоступен — молча */ });
    }

    // ============================================================
    // R843: источники весов (HuggingFace)
    // ============================================================
    //
    // ПОЧЕМУ БРАУЗЕР НЕ ХОДИТ НА ХАБ. Веса качает воркер себе на том: у него
    // есть HF_TOKEN и место, у браузера — ни того, ни другого. Страница видит
    // только состояние (GET status) и просит загрузку (POST pull); токен
    // воркера подставляет сервер (/api/v1/media/hf/*, R222).

    var hfBackendId = '';
    // R852: выбранный медиа-бэкенд. Задания, артефакты и источники весов — у него.
    var backendsCache = [];
    var capsByBackend = {};
    var selectedBackendId = '';
    var hfPollTimer = null;

    // formatBytes — размер по-человечески. Округление вниз: «10.0 ГБ» на
    // несобранной загрузке честнее, чем «10.9».
    function formatBytes(bytes) {
        var n = Number(bytes) || 0;
        if (n <= 0) return '—';
        var mb = n / (1024 * 1024);
        if (mb < 1024) return (mb < 10 ? mb.toFixed(1) : String(Math.floor(mb))) + t('media.units.mb', ' МБ');
        return (mb / 1024).toFixed(1) + t('media.units.gb', ' ГБ');
    }

    // hfState — состояние установки словами и классом бейджа.
    function hfState(install) {
        install = install || {};
        if (install.ready) return { label: t('media.hf.state_ready', 'готово'), badge: 'badge-success' };
        if ((install.partials || []).length) return { label: t('media.hf.state_pulling', 'качается'), badge: 'badge-warning' };
        if ((install.missing || []).length) return { label: t('media.hf.state_missing', 'не хватает файлов'), badge: 'badge-error' };
        return { label: t('media.hf.state_none', 'нет весов'), badge: 'badge-error' };
    }

    // hfPercent — процент загрузки (0..100).
    function hfPercent(pull) {
        var p = (pull && pull.progress) || {};
        var n = Number(p.percent);
        if (!isFinite(n)) return 0;
        return Math.max(0, Math.min(100, Math.round(n)));
    }

    // hfActivePull — активная загрузка этого источника.
    function hfActivePull(data, ref) {
        var pulls = (data && data.pulls) || [];
        for (var i = 0; i < pulls.length; i++) {
            if (pulls[i].ref === ref && pulls[i].phase === 'running') return pulls[i];
        }
        return null;
    }

    // hfModelRows — строки моделей из ответа status. Возвращает ДАННЫЕ, а не
    // HTML: именно их проверяет тест без DOM (webui/tests/media-hf-sources.test.js),
    // а рендер ниже только раскладывает по элементам.
    function hfModelRows(data) {
        return ((data && data.models) || []).map(function (m) {
            var install = m.install || {};
            var src = m.source || null;
            var state = hfState(install);
            var active = hfActivePull(data, m.ref);
            return {
                ref: m.ref || (m.engine + '/' + m.model),
                engine: m.engine,
                model: m.model,
                kind: m.kind,
                enabled: m.enabled !== false,
                hasSource: !!src,
                repo: src ? src.repo : '',
                revision: src ? (src.revision || 'main') : '',
                sourceKey: src ? (src.key || '') : '',
                ready: !!install.ready,
                stateLabel: state.label,
                stateBadge: state.badge,
                reason: install.reason || '',
                dir: install.dir || '',
                sizeText: install.totalBytes
                    ? t('media.hf.size_of',
                        formatBytes(install.installedBytes) + ' из ' + formatBytes(install.totalBytes),
                        { installed: formatBytes(install.installedBytes), total: formatBytes(install.totalBytes) })
                    : '',
                missingCount: (install.missing || []).length,
                partials: (install.partials || []).slice(0, 3),
                pulling: active ? active.id : '',
                pullPercent: active ? hfPercent(active) : 0,
                canPull: !!src && !install.ready && !active,
                // Удалять есть что, если у модели ЕСТЬ источник и на диске
                // что-то лежит: установка, недокачанный .part или файлы. Один
                // лишь каталог установки (dir есть всегда, пока источник
                // заявлен) — не повод предлагать «Удалить»: кнопка вела бы к
                // «нечего удалять». У модели без источника удалять нечего by
                // definition — её веса в образе движка.
                canRemove: !!src && (!!install.ready || (install.partials || []).length > 0 ||
                    Number(install.installedBytes) > 0),
            };
        });
    }

    // hfPullRows — активные и недавние загрузки.
    function hfPullRows(data) {
        return ((data && data.pulls) || []).map(function (p) {
            var err = p.error || null;
            return {
                id: p.id,
                ref: p.ref,
                phase: p.phase,
                percent: hfPercent(p),
                running: p.phase === 'running',
                repo: p.repo || '',
                revision: p.revision || 'main',
                errorCode: err ? (err.code || '') : '',
                errorText: err ? (err.message || '') : '',
                hint: err ? (err.hint || '') : '',
                startedAt: p.startedAt || '',
            };
        });
    }

    // renderHfModels — строки моделей: что за модель, откуда веса, готово ли, и
    // кнопки. Кнопки несут data-hf-*, обработчик один (делегирование): строки
    // перерисовываются опросом, и навешивать обработчики на каждую значило бы
    // терять их при каждом обновлении.
    function renderHfModels(data) {
        var box = byId('mediaHfModels');
        if (!box) return;
        var rows = hfModelRows(data);
        if (!rows.length) {
            box.textContent = t('media.hf.empty', 'Каталог движков пуст');
            return;
        }
        box.innerHTML = rows.map(function (r) {
            var src = r.hasSource
                ? '<span style="font-family:monospace">' + escapeHTML(r.repo) + '@' + escapeHTML(r.revision) + '</span>'
                : '<span class="form-hint">' + escapeHTML(t('media.hf.no_source', 'источник не заявлен (веса в образе движка)')) + '</span>';
            var flags = '';
            if (!r.enabled) flags += ' <span class="badge">' + escapeHTML(t('media.hf.engine_disabled', 'движок выключен')) + '</span>';
            if (r.pulling) flags += ' <span class="badge badge-warning">' + r.pullPercent + '%</span>';
            var detail = '';
            if (!r.ready && r.reason) detail = '<div class="form-hint">' + escapeHTML(r.reason) + '</div>';
            var actions = '';
            if (r.canPull) {
                actions += ' <button type="button" class="btn btn-secondary btn-sm" data-hf-action="pull" ' +
                    'data-hf-ref="' + escapeHTML(r.ref) + '">' + escapeHTML(t('media.hf.pull', 'Скачать')) + '</button>';
            }
            if (r.pulling) {
                actions += ' <button type="button" class="btn btn-secondary btn-sm" data-hf-action="cancel" ' +
                    'data-hf-id="' + escapeHTML(r.pulling) + '">' + escapeHTML(t('media.hf.cancel', 'Отменить')) + '</button>';
            }
            if (r.canRemove && !r.pulling) {
                actions += ' <button type="button" class="btn btn-secondary btn-sm" data-hf-action="remove" ' +
                    'data-hf-ref="' + escapeHTML(r.ref) + '">' + escapeHTML(t('media.hf.remove', 'Удалить')) + '</button>';
            }
            return '<div class="media-hf-row" style="display:flex;gap:8px;align-items:center;flex-wrap:wrap;padding:4px 0">' +
                '<strong style="font-family:monospace">' + escapeHTML(r.ref) + '</strong>' +
                '<span class="badge ' + r.stateBadge + '">' + escapeHTML(r.stateLabel) + '</span>' +
                (r.sizeText ? '<span>' + escapeHTML(r.sizeText) + '</span>' : '') +
                src + flags + actions + detail + '</div>';
        }).join('');
    }

    // renderHfPulls — активные и недавние загрузки: процент, фаза, причина отказа.
    function renderHfPulls(data) {
        var box = byId('mediaHfPulls');
        if (!box) return;
        var rows = hfPullRows(data);
        if (!rows.length) {
            box.textContent = '';
            return;
        }
        box.innerHTML = rows.slice(0, 8).map(function (r) {
            var badge = statusBadgeClass(r.running ? 'running' : (r.phase === 'done' ? 'completed' : r.phase));
            var text = '<span style="font-family:monospace">' + escapeHTML(r.ref) + '</span> ' +
                '<span class="badge ' + badge + '">' + escapeHTML(r.phase) + '</span> ' +
                (r.running ? r.percent + '%' : '');
            if (r.errorText) {
                text += ' <span class="form-hint">' + escapeHTML(r.errorCode ? r.errorCode + ': ' : '') +
                    escapeHTML(r.errorText) + (r.hint ? ' — ' + escapeHTML(r.hint) : '') + '</span>';
            }
            return '<div class="media-hf-pull" style="padding:2px 0">' + text + '</div>';
        }).join('');
    }

    // hfShowMessage — сообщение об ошибке действия (pull/cancel/remove).
    // Отдельная строка, а не badge: причина отказа хаба длинная (gated/лицензия).
    function hfShowMessage(text, isError) {
        var box = byId('mediaHfMessage');
        if (!box) return;
        box.textContent = text || '';
        box.style.color = isError ? 'var(--danger-color, #c0392b)' : '';
    }

    // postHf — POST к админ-поверхности источников. Свой разбор ошибки, потому
    // что fetchJSON теряет code/hint: «403» без «примите лицензию» бесполезен.
    function postHf(path, body) {
        var url = '/api/v1/media/hf/' + path + '?backend=' + encodeURIComponent(hfBackendId);
        return fetch(url, {
            method: 'POST',
            credentials: 'same-origin',
            headers: Object.assign({ 'Content-Type': 'application/json' }, headers()),
            body: JSON.stringify(body || {}),
        }).then(function (r) {
            return r.text().then(function (raw) {
                var data = null;
                try { data = raw ? JSON.parse(raw) : null; } catch (e) { data = null; }
                if (!r.ok) {
                    var e = (data && data.error) || {};
                    var err = new Error(e.message || ('HTTP ' + r.status));
                    err.code = e.code || '';
                    err.hint = e.hint || '';
                    throw err;
                }
                return data;
            });
        });
    }

    function renderHf(data) {
        renderHfModels(data);
        renderHfPulls(data);
        var badge = byId('mediaHfBadge');
        if (badge) {
            var rows = hfModelRows(data);
            var ready = rows.filter(function (r) { return r.ready; }).length;
            var withSource = rows.filter(function (r) { return r.hasSource; }).length;
            badge.textContent = withSource
                ? t('media.hf.badge_ready', ready + ' из ' + withSource + ' готово', { ready: ready, total: withSource })
                : t('media.hf.no_sources', 'источников нет');
            badge.className = 'badge ' + (withSource && ready === withSource ? 'badge-success'
                : (ready > 0 ? 'badge-warning' : 'badge-info'));
        }
        // Опрос, пока идёт хотя бы одна загрузка: без него «Скачать» показывало
        // бы 0% до перезагрузки страницы.
        var active = ((data && data.pulls) || []).some(function (p) { return p.phase === 'running'; });
        if (hfPollTimer) { window.clearTimeout(hfPollTimer); hfPollTimer = null; }
        if (active) {
            hfPollTimer = window.setTimeout(function () { refreshHf(); }, 1500);
        }
    }

    // refreshHf — состояние источников. Молча, если ручки нет (старый воркер):
    // страница «Медиа» не должна ломаться из-за отсутствия R843 на воркере.
    function refreshHf() {
        if (!hfBackendId) return Promise.resolve(null);
        return fetchJSON('/api/v1/media/hf/status?backend=' + encodeURIComponent(hfBackendId))
            .then(function (data) {
                renderHf(data);
                return data;
            })
            .catch(function () { return null; });
    }

    // hfAction — «Скачать»/«Отменить»/«Удалить».
    function hfAction(action, ref, id) {
        hfShowMessage('', false);
        var body = {};
        if (action === 'pull' || action === 'remove') body.ref = ref;
        if (action === 'cancel') body.id = id;
        if (action === 'remove' && !window.confirm(t('media.hf.confirm_remove',
            'Удалить веса ' + ref + ' с диска воркера?', { ref: ref }))) {
            return Promise.resolve(null);
        }
        return postHf(action === 'pull' ? 'pull' : (action === 'cancel' ? 'cancel' : 'cleanup'), body)
            .then(function (out) {
                hfShowMessage(action === 'pull'
                    ? t('media.hf.pull_started', 'Загрузка запущена: ' + ref + '. Прогресс — ниже.', { ref: ref })
                    : (action === 'cancel'
                        ? t('media.hf.cancel_requested', 'Отмена запрошена')
                        : t('media.hf.removed', 'Веса удалены: ' + ref, { ref: ref })), false);
                return refreshHf().then(function () { return out; });
            })
            .catch(function (e) {
                hfShowMessage((e.code ? e.code + ': ' : '') + e.message + (e.hint ? ' — ' + e.hint : ''), true);
                refreshHf();
                return null;
            });
    }

    function submit(ev) {
        ev.preventDefault();
        var fmtEl = byId('mediaFormat');
        var modelEl = byId('mediaModel');
        var stepsEl = byId('mediaSteps');
        var promptEl = byId('mediaPrompt');
        var format = fmtEl ? fmtEl.value : 'wav';
        var steps = stepsEl ? parseInt(stepsEl.value, 10) || 3 : 3;
        var body = { format: format, steps: steps };
        // Пусто — модель по умолчанию у воркера (форма работает и без
        // capabilities: тогда списка нет и поле не отправляется).
        if (modelEl && modelEl.value) body.model = modelEl.value;
        if (promptEl && promptEl.value) body.prompt = promptEl.value;
        fetchJSON('/api/v1/media/jobs', {
            method: 'POST',
            headers: Object.assign({ 'Content-Type': 'application/json' }, headers()),
            body: JSON.stringify(body)
        }).then(function (job) {
            var backend = job.backend || '';
            if (!backend) {
                // POST через админ-API не возвращает backend: берём первый из списка.
                return fetchJSON('/api/v1/media/backends').then(function (d) {
                    var id = selectBackend((d && d.backends) || [], selectedBackendId);
                    return pollJob(job.id, id, format);
                });
            }
            return pollJob(job.id, backend, format);
        }).catch(function (e) {
            var box = byId('mediaJobStatus');
            if (box) box.textContent = e.message;
        });
    }

    function init() {
        restoreMediaDraft();
        var form = byId('mediaJobForm');
        if (form) {
            form.addEventListener('submit', submit);
            // Ввод/смена модели или формата (включая select'ы) сохраняются как
            // черновик; модельный select/format восстанавливаются в applyCaps.
            form.addEventListener('input', saveMediaDraft);
            form.addEventListener('change', saveMediaDraft);
        }
        // R843: кнопки «Скачать»/«Отменить»/«Удалить» — одно делегирование на
        // контейнер. Строки перерисовываются опросом, поэтому обработчик,
        // навешенный на кнопку, исчезал бы вместе с ней.
        var hfBox = byId('mediaHfModels');
        if (hfBox) {
            hfBox.addEventListener('click', function (ev) {
                var btn = ev.target && ev.target.closest ? ev.target.closest('[data-hf-action]') : null;
                if (!btn) return;
                ev.preventDefault();
                hfAction(btn.getAttribute('data-hf-action'),
                    btn.getAttribute('data-hf-ref') || '',
                    btn.getAttribute('data-hf-id') || '');
            });
        }
        // Смена модели переставляет допустимые форматы (ACE-Step: wav/flac/mp3;
        // mesh-движок: glb). Без этого можно было бы запросить формат, которого
        // у выбранной модели нет, и получить 400 уже после отправки.
        var backendSel = byId('mediaBackendSelect');
        if (backendSel) backendSel.addEventListener('change', saveMediaDraft);
        if (backendSel) backendSel.addEventListener('change', onBackendChange);
        var modelSel = byId('mediaModel');
        if (modelSel) {
            modelSel.addEventListener('change', function () {
                refreshFormatOptions(capsCache);
                renderModelHint(capsCache);
            });
        }
        gate();
        window.setInterval(gate, 15000);
        window.addEventListener('hashchange', gate);
        refreshJobs();
        window.setInterval(function () {
            if (document.querySelector(NAV) && nav().style.display !== 'none') refreshJobs();
        }, 5000);
        // Источники весов — тот же такт, что у заданий: страницу открывают,
        // чтобы понять «чего не хватает», и держать её в актуальном состоянии
        // должно само обновление, а не кнопка «обновить страницу».
        window.setInterval(function () {
            if (document.querySelector(NAV) && nav().style.display !== 'none') refreshHf();
        }, 10000);
    }

    if (document.readyState === 'loading') {
        document.addEventListener('DOMContentLoaded', init);
    } else {
        init();
    }

    // Чистые помощники отдаются наружу ради теста без DOM
    // (webui/tests/media-page-models.test.js): список моделей, форматы, имя
    // артефакта и подпись capabilities проверяются без браузера.
    window.MediaPage = {
        gate: gate,
        refreshJobs: refreshJobs,
        modelOptions: modelOptions,
        formatsFor: formatsFor,
        capsSignature: capsSignature,
        engineHealthMap: engineHealthMap,
        healthSignature: healthSignature,
        artifactNameFor: artifactNameFor,
        jobArtifactName: jobArtifactName,
        jobArtifactFormat: jobArtifactFormat,
        jobEngineName: jobEngineName,
        isAudioFormat: isAudioFormat,
        // R843: источники весов — чистые помощники для теста без DOM.
        formatBytes: formatBytes,
        hfState: hfState,
        hfPercent: hfPercent,
        hfActivePull: hfActivePull,
        hfModelRows: hfModelRows,
        hfPullRows: hfPullRows,
        refreshHf: refreshHf,
        backendOptions: backendOptions,
        selectBackend: selectBackend,
        _draft: {
            collectMediaDraft: collectMediaDraft,
            saveMediaDraft: saveMediaDraft,
            restoreMediaDraft: restoreMediaDraft
        }
    };
})();
