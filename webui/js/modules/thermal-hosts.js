// thermal-hosts.js — R774r/R775 (2026-11-26): обдув ПО ФИЗИЧЕСКОМУ ХОСТУ.
//
// ЧТО ЗДЕСЬ. Карточка «Обдув по хостам» на странице «Бэкенды»: одна карточка на
// физический хост (несколько воркеров на одной машине делят вентиляторы), внутри —
// чипы воркеров и кнопка «Обдув», открывающая окно с интерактивной кривой.
//
// ГРАФИК. Vendored Chart.js 4 + chartjs-plugin-dragdata (MIT, локальные файлы в
// webui/js/vendor — CDN в проекте запрещён проверкой ассетов). Точки кривой
// перетаскиваются мышью/пальцем, снап 1 °C / 1 %, добавление и удаление точки —
// кнопками. Если Chart.js не загрузился (битый образ), окно честно переходит на
// статичный SVG-фолбэк и текстовое поле — управление не пропадает.
(function () {
    'use strict';
    var HOST_ID = 'thermalHostsHost';
    var API = '/api/v1/thermal/hosts';

    function esc(s) {
        return String(s === undefined || s === null ? '' : s)
            .replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;')
            .replace(/"/g, '&quot;').replace(/'/g, '&#39;');
    }
    function t(key, fallback) {
        if (window.I18N && typeof window.I18N.t === 'function') {
            var v = window.I18N.t(key);
            if (v && v !== key) { return v; }
        }
        return fallback || key;
    }
    function apiBase() {
        var cfg = window.WEBUI_CONFIG || {};
        return String(cfg.API_BASE_URL || cfg.API_BASE || (window.location && window.location.origin) || '').replace(/\/+$/, '');
    }
    function headers() {
        var h = { 'Content-Type': 'application/json' };
        if (window.Api && typeof window.Api.getAuthHeaders === 'function') {
            var a = window.Api.getAuthHeaders() || {};
            Object.keys(a).forEach(function (k) { h[k] = a[k]; });
        }
        if (!h['X-API-Token']) {
            var cfg = window.WEBUI_CONFIG || {};
            var tk = cfg.API_TOKEN || '';
            if (!tk) { try { tk = localStorage.getItem('apiToken') || ''; } catch (e) { tk = ''; } }
            if (tk) { h['X-API-Token'] = tk; }
        }
        return h;
    }
    function req(method, path, body) {
        var init = { method: method, headers: headers() };
        if (body !== undefined) { init.body = JSON.stringify(body); }
        return fetch(apiBase() + path, init).then(function (r) {
            return r.text().then(function (txt) {
                var parsed = null;
                try { parsed = txt ? JSON.parse(txt) : null; } catch (e) { parsed = null; }
                if (!r.ok) {
                    var msg = (parsed && (parsed.error || parsed.message)) || ('HTTP ' + r.status);
                    throw new Error(msg);
                }
                return parsed;
            });
        });
    }

    // ---------- чистые функции (тест без DOM) ----------

    // R909 follow-up: API группирует по GPU UUID, а воркеры без метрик
    // (mediaworker/trainer) — по имени контейнера. На одном Docker-хосте это
    // даёт несколько карточек и подпись «imageworker» вместо хоста. Для
    // визуального отображения объединяем группы, чьи адреса — имена сервисов
    // без сетевого адреса (нет точки/двоеточия), в одну карточку «Локальный
    // хост». Это только отображение; настоящую идентичность хоста и переделку
    // модуля обдува ведём отдельным будущим планом.
    function looksLikeNetworkHost(host) {
        var h = String(host || '').trim();
        return h.indexOf('.') >= 0 || h.indexOf(':') >= 0;
    }

    function isLocalServiceGroup(row) {
        if (!row.backends.length) { return false; }
        return row.backends.every(function (b) {
            var h = String(b.host || '').trim();
            return h !== '' && !looksLikeNetworkHost(h);
        });
    }

    function localGroupScore(row) {
        return (row.hasAgent ? 4 : 0) + (row.cppWorkerPort > 0 ? 2 : 0) +
            (row.channels.length ? 1 : 0) + (row.thermal ? 1 : 0);
    }

    function mergeLocalHostRows(rows) {
        var local = [];
        var remote = [];
        rows.forEach(function (row) {
            if (isLocalServiceGroup(row)) local.push(row); else remote.push(row);
        });
        if (!local.length) return remote;

        var rep = local.slice().sort(function (a, b) {
            return localGroupScore(b) - localGroupScore(a);
        })[0];
        var byId = {};
        var backends = [];
        var maxTemp = 0;
        local.forEach(function (row) {
            if (row.maxTemp > maxTemp) maxTemp = row.maxTemp;
            row.backends.forEach(function (b) {
                if (byId[b.id]) return;
                byId[b.id] = true;
                backends.push(b);
            });
        });
        backends.sort(function (a, b) { return String(a.id).localeCompare(String(b.id)); });
        return [Object.assign({}, rep, {
            hostLabel: t('thermal.local_host', 'Локальный хост'),
            backends: backends,
            maxTemp: maxTemp,
            localGroup: true,
            localMerged: local.length > 1,
        })].concat(remote);
    }

    function hostRows(data) {
        var rows = ((data && data.hosts) || []).map(function (h) {
            var th = h.thermal || {};
            var chans = th.channels || [];
            var temps = chans.map(function (c) { return c.tempC; }).filter(function (v) { return typeof v === 'number' && v > 0; });
            return {
                host: String(h.host || ''),
                hostLabel: String(h.hostLabel || h.host || ''),
                backends: (h.backends || []).map(function (b) {
                    return {
                        id: String(b.id || ''),
                        host: String(b.host || ''),
                        type: String(b.type || b.backendType || ''),
                        role: String(b.role || ''),
                        status: String(b.status || ''),
                    };
                }),
                cppWorkerPort: h.cppWorkerPort || 0,
                hasAgent: !!h.hasAgent,
                agentPort: h.agentPort || 0,
                agentError: String(h.agentError || ''),
                hint: String(th.hint || ''),
                locked: !!th.controlLocked,
                controllable: th.controllable || 0,
                maxTemp: temps.length ? Math.max.apply(null, temps) : 0,
                channels: chans,
                profile: th.profile || null,
                thermal: h.thermal || null,
                localGroup: false,
                localMerged: false,
            };
        });
        return mergeLocalHostRows(rows);
    }

    function pointsToText(points) {
        return (points || []).map(function (p) { return p.tempC + ':' + p.duty; }).join(', ');
    }
    function parsePoints(text) {
        var out = [];
        String(text || '').split(/[,;\n]+/).forEach(function (chunk) {
            var s = chunk.trim();
            if (!s) { return; }
            var m = s.match(/^(-?\d+)\s*(?:[:>\u2014-]=?)\s*(-?\d+)$/);
            if (!m) { out.push({ error: 'не разобрана точка «' + s + '»' }); return; }
            out.push({ tempC: parseInt(m[1], 10), duty: parseInt(m[2], 10) });
        });
        return out;
    }
    function sortPoints(points) {
        return (points || []).slice().sort(function (a, b) { return a.tempC - b.tempC; });
    }
    function clampPoint(p) {
        var tempC = Math.max(20, Math.min(110, Math.round(p.tempC)));
        var duty = Math.max(1, Math.min(100, Math.round(p.duty)));
        return { tempC: tempC, duty: duty };
    }
    // addPoint — новая точка в САМЫЙ БОЛЬШОЙ промежуток по температуре.
    function addPoint(points) {
        var pts = sortPoints(points);
        if (!pts.length) { return [{ tempC: 60, duty: 50 }]; }
        if (pts.length === 1) { return [pts[0], clampPoint({ tempC: pts[0].tempC + 10, duty: Math.min(100, pts[0].duty + 10) })]; }
        var bestGap = -1, at = 1;
        for (var i = 1; i < pts.length; i++) {
            var gap = pts[i].tempC - pts[i - 1].tempC;
            if (gap > bestGap) { bestGap = gap; at = i; }
        }
        var mid = clampPoint({
            tempC: (pts[at - 1].tempC + pts[at].tempC) / 2,
            duty: (pts[at - 1].duty + pts[at].duty) / 2,
        });
        pts.splice(at, 0, mid);
        return pts;
    }
    // removeNearestPoint — убрать точку, ближайшую по температуре к указанной.
    function removeNearestPoint(points, tempC) {
        var pts = sortPoints(points);
        if (pts.length <= 2) { return pts; }
        var idx = 0, best = Infinity;
        pts.forEach(function (p, i) {
            var d = Math.abs(p.tempC - tempC);
            if (d < best) { best = d; idx = i; }
        });
        pts.splice(idx, 1);
        return pts;
    }
    function curveSvg(points, minDuty, maxDuty, currentTemp) {
        var w = 360, h = 140, pad = 10, lo = 20, hi = 100;
        (points || []).forEach(function (p) {
            if (p.tempC < lo) { lo = p.tempC; }
            if (p.tempC > hi) { hi = p.tempC; }
        });
        if (hi - lo < 10) { hi = lo + 10; }
        var minY = Math.max(1, minDuty || 1), maxY = Math.max(minY, maxDuty || 100);
        var x = function (v) { return pad + (v - lo) * (w - 2 * pad) / (hi - lo); };
        var y = function (v) { return h - pad - (v - minY) * (h - 2 * pad) / Math.max(1, maxY - minY); };
        var coords = sortPoints(points).map(function (p) { return x(p.tempC) + ',' + y(p.duty); }).join(' ');
        var marker = '';
        if (typeof currentTemp === 'number' && currentTemp > 0) {
            marker = '<line x1="' + x(currentTemp) + '" y1="' + pad + '" x2="' + x(currentTemp) + '" y2="' + (h - pad) +
                '" stroke="var(--danger, #d9534f)" stroke-width="1" stroke-dasharray="3 3"></line>';
        }
        return '<svg width="' + w + '" height="' + h + '" viewBox="0 0 ' + w + ' ' + h + '" ' +
            'style="background:var(--bg-secondary);border:1px solid var(--border-color);border-radius:6px;display:block;">' +
            '<polyline fill="none" stroke="var(--primary, #4a9eff)" stroke-width="2" points="' + coords + '"></polyline>' +
            marker + '</svg>';
    }
    // chartConfig — конфиг Chart.js (чистая функция: тест видит данные/оси/снап).
    function chartConfig(points, currentTemp) {
        var pts = sortPoints(points);
        return {
            type: 'line',
            data: {
                datasets: [
                    {
                        label: t('thermal.duty', 'обороты, %'),
                        data: pts.map(function (p) { return { x: p.tempC, y: p.duty }; }),
                        borderColor: '#4a9eff',
                        backgroundColor: 'rgba(74,158,255,.25)',
                        pointRadius: 6,
                        pointHoverRadius: 8,
                        tension: 0,
                    },
                    {
                        label: t('thermal.now', 'сейчас'),
                        data: (typeof currentTemp === 'number' && currentTemp > 0)
                            ? [{ x: currentTemp, y: 1 }, { x: currentTemp, y: 100 }] : [],
                        borderColor: 'rgba(217,83,79,.9)',
                        borderDash: [4, 4],
                        borderWidth: 1,
                        pointRadius: 0,
                        showLine: true,
                    },
                ],
            },
            options: {
                responsive: true,
                maintainAspectRatio: false,
                animation: false,
                scales: {
                    x: { type: 'linear', min: 20, max: 105, title: { display: true, text: '°C' } },
                    y: { min: 0, max: 100, title: { display: true, text: '%' } },
                },
                plugins: {
                    legend: { display: false },
                    dragData: {
                        round: 0,
                        showTooltip: true,
                        onDragStart: function () { return true; },
                        onDrag: function (e, datasetIndex, index, value) {
                            if (datasetIndex !== 0) { return false; }
                            return true;
                        },
                        onDragEnd: function (e, datasetIndex, index, value) {
                            if (datasetIndex !== 0) { return; }
                            window.ThermalHosts._onPointMoved(index, clampPoint({ tempC: value.x, duty: value.y }));
                        },
                    },
                },
            },
        };
    }

    // ---------- состояние и рендер ----------

    var state = { data: null, openHost: '', hint: '', busy: false, profile: null, draft: null };

    function hostEl() { return document.getElementById(HOST_ID); }

    function render() {
        var box = hostEl();
        if (!box) { return; }
        var rows = hostRows(state.data);
        if (!rows.length) {
            box.innerHTML = '<div class="loading-cell">' + esc(t('thermal.no_hosts', 'Хосты не найдены (бэкенды не зарегистрированы)')) + '</div>';
            return;
        }
        box.innerHTML = rows.map(function (r) {
            var chips = r.backends.map(function (b) {
                return '<span class="badge" style="display:inline-flex;gap:4px;align-items:center;padding:3px 8px;margin:2px;border:1px solid var(--border-color);border-radius:10px;font-size:var(--font-size-xs);background:var(--bg-secondary);">' +
                    escape(b.id) + (b.type ? ' · ' + escape(b.type) : '') + '</span>';
            }).join('');
            var tempBadge = r.maxTemp ? '<span class="badge" style="padding:3px 8px;border-radius:10px;font-size:var(--font-size-xs);' +
                (r.maxTemp >= 85 ? 'background:rgba(217,83,79,.18);color:var(--danger,#d9534f);border:1px solid rgba(217,83,79,.5);'
                                 : 'background:rgba(92,184,92,.14);color:var(--success,#5cb85c);border:1px solid rgba(92,184,92,.4);') +
                '">' + r.maxTemp + ' °C</span>' : '';
            var hasExecutor = r.hasAgent || r.cppWorkerPort > 0;
            var status = !hasExecutor
                ? t('thermal.no_agent', 'воркер на хосте не отдаёт обдув (нет cppworker)')
                : (r.agentError
                    ? t('thermal.agent_error', 'ошибка: ') + r.agentError
                    : (!r.channels.length
                        ? t('thermal.no_channels', 'каналы обдува не найдены (нужен доступ к hwmon/IPMI)')
                        : t('thermal.channels', 'каналов: ') + r.channels.length + ' · ' + t('thermal.controllable', 'управляемых: ') + r.controllable +
                          (r.locked ? ' · ' + t('thermal.locked', 'управление заперто токеном') : '')));
            var canOpen = hasExecutor && !r.agentError && !r.locked && r.channels.length > 0;
            return '<div class="card" data-host="' + escape(r.host) + '"' +
                (r.localGroup ? ' data-thermal-local="1"' : '') +
                ' style="margin-bottom:10px;">' +
                '<div class="card-header" style="display:grid;grid-template-columns:1fr auto;gap:8px;align-items:center;">' +
                '<div style="display:flex;gap:8px;align-items:center;flex-wrap:wrap;">' +
                '<h3 style="margin:0;font-size:var(--font-size-md);"><i class="fas fa-server section-icon-i"></i> ' + escape(r.hostLabel || r.host) + '</h3>' +
                tempBadge + '</div>' +
                '<button type="button" class="btn btn-secondary" data-thermal-open="' + escape(r.host) + '"' + (canOpen ? '' : ' disabled') + '>' +
                escape(t('thermal.open', 'Обдув')) + '</button></div>' +
                '<div class="card-body" style="padding-top:8px;">' +
                '<div style="margin-bottom:6px;display:flex;flex-wrap:wrap;gap:4px;">' + chips + '</div>' +
                '<div style="font-size:var(--font-size-xs);color:var(--text-muted);">' + escape(status) + '</div>' +
                '</div></div>';
        }).join('') + (state.hint ? '<div class="bm-hint">' + escape(state.hint) + '</div>' : '');
    }

    function escape(s) { return esc(s); }

    // ---------- модальное окно с интерактивным графиком ----------

    var chart = null;

    function modalField(label, id, value, opts) {
        var o = opts || {};
        return '<label style="display:flex;flex-direction:column;gap:2px;font-size:var(--font-size-xs);color:var(--text-muted);">' +
            esc(label) +
            '<input type="number" id="' + id + '" class="form-control" style="width:100%;min-width:64px;" ' +
            'min="' + (o.min !== undefined ? o.min : 0) + '" max="' + (o.max !== undefined ? o.max : 100) + '" value="' + esc(value) + '"></label>';
    }

    function openModal(host) {
        var row = hostRows(state.data).filter(function (r) { return r.host === host; })[0];
        if (!row) { return; }
        closeModal();
        state.openHost = host;
        var p = row.profile || { name: 'default', points: [{ tempC: 40, duty: 30 }, { tempC: 85, duty: 100 }], minDuty: 25, maxDuty: 100, stepLimit: 15, hysteresisC: 3 };
        state.draft = sortPoints(p.points).map(clampPoint);
        var canChart = !!(window.Chart && window.Chart.__dragDataLoaded !== false);
        var overlay = document.createElement('div');
        overlay.id = 'thermalHostModal';
        overlay.style.cssText = 'position:fixed;inset:0;background:rgba(0,0,0,.55);z-index:9999;display:flex;align-items:center;justify-content:center;padding:12px;';
        overlay.innerHTML = '<div style="background:var(--bg-primary,#1b1f24);border:1px solid var(--border-color);border-radius:10px;padding:16px;max-width:720px;width:96%;max-height:94vh;overflow:auto;">' +
            '<div style="display:flex;justify-content:space-between;align-items:center;gap:8px;margin-bottom:10px;">' +
            '<strong style="font-size:var(--font-size-md);">' + esc(t('thermal.title', 'Обдув хоста')) + ' · ' + esc(row.hostLabel || host) +
            (row.maxTemp ? ' · ' + row.maxTemp + ' °C' : '') + '</strong>' +
            '<button type="button" class="btn btn-secondary" id="thermalHostClose">✕</button></div>' +
            (canChart
                ? '<div style="position:relative;height:260px;"><canvas id="thermalHostChart"></canvas></div>'
                : '<div id="thermalHostCurveFallback">' + curveSvg(state.draft, p.minDuty, p.maxDuty, row.maxTemp) + '</div>') +
            '<div style="display:flex;gap:8px;flex-wrap:wrap;margin-top:8px;align-items:center;">' +
            '<button type="button" class="btn btn-secondary" id="thermalAddPoint">+ ' + esc(t('thermal.add_point', 'точка')) + '</button>' +
            '<button type="button" class="btn btn-secondary" id="thermalRemovePoint">− ' + esc(t('thermal.remove_point', 'точка')) + '</button>' +
            '<span style="font-size:var(--font-size-xs);color:var(--text-muted);">' + esc(t('thermal.drag_hint', 'точки можно перетаскивать мышью или пальцем')) + '</span>' +
            '</div>' +
            '<div style="display:grid;grid-template-columns:repeat(auto-fit,minmax(90px,1fr));gap:8px;margin-top:10px;align-items:end;">' +
            modalField('min %', 'thermalHostMin', p.minDuty, { min: 1, max: 100 }) +
            modalField('max %', 'thermalHostMax', p.maxDuty, { min: 1, max: 100 }) +
            modalField(t('thermal.step', 'шаг %'), 'thermalHostStep', p.stepLimit, { min: 0, max: 100 }) +
            modalField(t('thermal.hyst', 'гист. °C'), 'thermalHostHyst', p.hysteresisC, { min: 0, max: 30 }) +
            '</div>' +
            '<label style="display:flex;flex-direction:column;gap:2px;margin-top:8px;font-size:var(--font-size-xs);color:var(--text-muted);">' +
            esc(t('thermal.points', 'точки «темп:обороты» (импорт/экспорт)')) +
            '<input type="text" id="thermalHostPoints" class="form-control" value="' + esc(pointsToText(state.draft)) + '"></label>' +
            '<div style="display:grid;grid-template-columns:auto auto;gap:8px;margin-top:10px;align-items:end;justify-content:start;">' +
            modalField(t('thermal.duty', 'обороты, %'), 'thermalHostDuty', 60, { min: 1, max: 100 }) +
            '<button type="button" class="btn btn-primary" id="thermalHostApply">' + esc(t('thermal.apply', 'Применить')) + '</button>' +
            '</div>' +
            '<div style="display:flex;gap:8px;flex-wrap:wrap;margin-top:8px;">' +
            '<button type="button" class="btn btn-secondary" id="thermalHostSaveProfile">' + esc(t('thermal.save_profile', 'Сохранить профиль')) + '</button>' +
            '<button type="button" class="btn btn-secondary" id="thermalHostRestore">' + esc(t('thermal.restore', 'Вернуть автоматику')) + '</button>' +
            '</div>' +
            '<div id="thermalHostHint" style="margin-top:10px;color:var(--warning,#e0a030);font-size:var(--font-size-xs);min-height:1em;">' + esc(state.hint || '') + '</div>' +
            '</div>';
        document.body.appendChild(overlay);
        overlay.addEventListener('click', function (ev) {
            var id = ev.target && ev.target.id;
            if (id === 'thermalHostClose' || ev.target === overlay) { closeModal(); return; }
            if (id === 'thermalAddPoint') { state.draft = addPoint(state.draft); syncDraft(row); return; }
            if (id === 'thermalRemovePoint') { state.draft = removeNearestPoint(state.draft, 60); syncDraft(row); return; }
            if (id === 'thermalHostApply') { applyDuty(host); return; }
            if (id === 'thermalHostRestore') { restoreAuto(host); return; }
            if (id === 'thermalHostSaveProfile') { saveProfile(host); return; }
        });
        var ptsInput = document.getElementById('thermalHostPoints');
        if (ptsInput) {
            ptsInput.addEventListener('change', function () {
                var parsed = parsePoints(ptsInput.value).filter(function (x) { return !x.error; });
                if (parsed.length >= 2) { state.draft = sortPoints(parsed).map(clampPoint); syncDraft(row); }
            });
        }
        if (canChart) { drawChart(); }
    }

    function _onPointMoved(index, p) {
        if (!state.draft || index === undefined || index < 0 || index >= state.draft.length) { return; }
        state.draft[index] = p;
        state.draft = sortPoints(state.draft).map(clampPoint);
        var row = hostRows(state.data).filter(function (r) { return r.host === state.openHost; })[0];
        syncDraft(row);
    }

    function drawChart() {
        var canvas = document.getElementById('thermalHostChart');
        if (!canvas || !window.Chart) { return; }
        var row = hostRows(state.data).filter(function (r) { return r.host === state.openHost; })[0];
        chart = new window.Chart(canvas, chartConfig(state.draft, row ? row.maxTemp : 0));
    }

    function syncDraft(row) {
        var ptsInput = document.getElementById('thermalHostPoints');
        if (ptsInput) { ptsInput.value = pointsToText(state.draft); }
        if (chart) {
            chart.data.datasets[0].data = state.draft.map(function (p) { return { x: p.tempC, y: p.duty }; });
            chart.update('none');
        } else {
            var fb = document.getElementById('thermalHostCurveFallback');
            if (fb && row) { fb.innerHTML = curveSvg(state.draft, row.profile ? row.profile.minDuty : 25, 100, row.maxTemp); }
        }
    }

    function closeModal() {
        if (chart) { try { chart.destroy(); } catch (e) { /* уже уничтожен */ } chart = null; }
        var el = document.getElementById('thermalHostModal');
        if (el && el.parentNode) { el.parentNode.removeChild(el); }
        state.openHost = '';
    }

    function modalHint(msg) {
        var el = document.getElementById('thermalHostHint');
        if (el) { el.textContent = msg; }
        state.hint = msg;
    }

    function applyDuty(host) {
        var duty = parseInt((document.getElementById('thermalHostDuty') || {}).value, 10);
        return req('POST', API + '/' + encodeURIComponent(host) + '/apply', { duty: duty }).then(function (resp) {
            modalHint(t('thermal.applied', 'применено: ') + ((resp && resp.applied) || []).join(', ') + (resp && resp.duty ? ' (' + resp.duty + ' %)' : ''));
            return load();
        }).catch(function (err) {
            modalHint(t('thermal.failed', 'не применено: ') + ((err && err.message) || err));
        });
    }
    function restoreAuto(host) {
        return req('POST', API + '/' + encodeURIComponent(host) + '/restore', {}).then(function (resp) {
            modalHint(t('thermal.restored', 'автоматика возвращена: ') + ((resp && resp.restored) || []).join(', '));
            return load();
        }).catch(function (err) {
            modalHint(t('thermal.failed', 'не применено: ') + ((err && err.message) || err));
        });
    }
    function saveProfile(host) {
        var num = function (id, fallback) {
            var v = parseInt((document.getElementById(id) || {}).value, 10);
            return isNaN(v) ? fallback : v;
        };
        var profile = {
            name: 'ui',
            points: state.draft || [],
            minDuty: num('thermalHostMin', 25),
            maxDuty: num('thermalHostMax', 100),
            stepLimit: num('thermalHostStep', 0),
            hysteresisC: num('thermalHostHyst', 0),
        };
        if (!(profile.minDuty >= 1)) { modalHint(t('thermal.bad_min', 'minDuty должен быть 1..100 (0 % останавливает вентилятор)')); return Promise.resolve(false); }
        if (!(profile.points && profile.points.length >= 2)) { modalHint(t('thermal.bad_points', 'нужно минимум две точки')); return Promise.resolve(false); }
        return req('PUT', API + '/' + encodeURIComponent(host) + '/profile', profile).then(function () {
            modalHint(t('thermal.profile_saved', 'профиль сохранён'));
            return load();
        }).catch(function (err) {
            modalHint(t('thermal.profile_failed', 'профиль не сохранён: ') + ((err && err.message) || err));
            return false;
        });
    }

    function load() {
        return req('GET', API).then(function (data) {
            state.data = data;
            render();
            return data;
        }).catch(function (err) {
            state.data = null;
            state.hint = t('thermal.load_failed', 'не удалось прочитать обдув хостов: ') + ((err && err.message) || err);
            render();
            return null;
        });
    }

    function mount() {
        var box = hostEl();
        if (!box || box.getAttribute('data-mounted') === '1') { return false; }
        box.setAttribute('data-mounted', '1');
        box.addEventListener('click', function (ev) {
            var host = ev.target && ev.target.getAttribute ? ev.target.getAttribute('data-thermal-open') : null;
            if (host) { openModal(host); }
        });
        load();
        return true;
    }

    window.ThermalHosts = {
        mount: mount, load: load, render: render, openModal: openModal, closeModal: closeModal,
        hostRows: hostRows, parsePoints: parsePoints, pointsToText: pointsToText, sortPoints: sortPoints,
        addPoint: addPoint, removeNearestPoint: removeNearestPoint, clampPoint: clampPoint,
        curveSvg: curveSvg, chartConfig: chartConfig,
        applyDuty: applyDuty, restoreAuto: restoreAuto, saveProfile: saveProfile,
        _onPointMoved: _onPointMoved,
        _state: state,
    };
    if (typeof document !== 'undefined' && document.addEventListener) {
        document.addEventListener('DOMContentLoaded', mount);
    }
})();
