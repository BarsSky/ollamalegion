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
    }

    function renderBackends(backends) {
        var box = byId('mediaBackends');
        if (!box) return;
        if (!backends || !backends.length) {
            box.textContent = t('media.no_backend', 'Нет медиа-бэкендов');
            return;
        }
        var rows = backends.map(function (b) {
            return '<div class="media-backend-row">' +
                '<strong>' + escapeHTML(b.id) + '</strong> — ' + escapeHTML(b.host) + ':' + b.mediaPort +
                ' <span class="badge">' + escapeHTML(b.status) + '</span></div>';
        });
        box.innerHTML = rows.join('');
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
            setVisible(backends.length > 0);
            renderBackends(backends);
            renderCounters(data && data.requests);
            return backends;
        }).catch(function () {
            setVisible(false);
            return [];
        });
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
                        var name = format === 'glb' ? 'output.glb' : 'output.wav';
                        var url = '/api/v1/media/artifacts/' + encodeURIComponent(id) + '/' + name +
                            '?backend=' + encodeURIComponent(backendId);
                        if (result) {
                            result.innerHTML = '<a href="' + url + '" target="_blank" rel="noopener">' +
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
            var b = backends[0];
            return fetchJSON('/api/v1/media/jobs?backend=' + encodeURIComponent(b.id)).then(function (list) {
                var jobs = (list && list.jobs) || [];
                if (!jobs.length) {
                    box.textContent = t('media.empty', 'Заданий пока нет');
                    return;
                }
                box.innerHTML = jobs.slice(0, 20).map(function (j) {
                    return '<div class="media-job-row">' + escapeHTML(j.id) + ' — ' + escapeHTML(j.state) +
                        ' ' + (j.progress || 0) + '%</div>';
                }).join('');
            });
        }).catch(function () { /* админ-API недоступен — молча */ });
    }

    function submit(ev) {
        ev.preventDefault();
        var fmtEl = byId('mediaFormat');
        var stepsEl = byId('mediaSteps');
        var promptEl = byId('mediaPrompt');
        var format = fmtEl ? fmtEl.value : 'wav';
        var steps = stepsEl ? parseInt(stepsEl.value, 10) || 3 : 3;
        var body = { format: format, steps: steps };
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
                    var b = (d.backends || [])[0];
                    return pollJob(job.id, b ? b.id : '', format);
                });
            }
            return pollJob(job.id, backend, format);
        }).catch(function (e) {
            var box = byId('mediaJobStatus');
            if (box) box.textContent = e.message;
        });
    }

    function init() {
        var form = byId('mediaJobForm');
        if (form) form.addEventListener('submit', submit);
        gate();
        window.setInterval(gate, 15000);
        window.addEventListener('hashchange', gate);
        refreshJobs();
        window.setInterval(function () {
            if (document.querySelector(NAV) && nav().style.display !== 'none') refreshJobs();
        }, 5000);
    }

    if (document.readyState === 'loading') {
        document.addEventListener('DOMContentLoaded', init);
    } else {
        init();
    }

    window.MediaPage = { gate: gate, refreshJobs: refreshJobs };
})();
