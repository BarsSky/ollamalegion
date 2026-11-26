// thermal-hosts.js — R774r (2026-11-26): обдув ПО ХОСТУ на странице «Бэкенды».
//
// ПОЧЕМУ ПО ХОСТУ. Несколько воркеров (текст + картинки) часто стоят на одной
// машине и делят вентиляторы; бэкенд — процесс, обдув — свойство железа. Поэтому
// карточка = ХОСТ, а внутри — чипы бэкендов, которые на нём живут (честно и не
// разрастается при добавлении воркеров).
//
// ЧТО РИСУЕТ: карточки хостов из GET /api/v1/thermal/hosts (хост, бэкенды, статус
// агента) и модальное окно «Обдув» с графиком кривой (SVG, свой, без CDN), полем
// оборотов, «Применить», «Вернуть автоматику» и сохранением профиля. Ручки —
// /api/v1/thermal/hosts/{host}/{profile|apply|restore}.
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

    // hostRows — карточки хостов из ответа /thermal/hosts (чистая функция).
    function hostRows(data) {
        return ((data && data.hosts) || []).map(function (h) {
            var th = h.thermal || {};
            var chans = th.channels || [];
            var temps = chans.map(function (c) { return c.tempC; }).filter(function (v) { return typeof v === 'number' && v > 0; });
            return {
                host: String(h.host || ''),
                backends: (h.backends || []).map(function (b) {
                    return { id: String(b.id || ''), type: String(b.type || b.backendType || ''), role: String(b.role || ''), status: String(b.status || '') };
                }),
                hasAgent: !!h.hasAgent,
                agentPort: h.agentPort || 0,
                agentError: String(h.agentError || ''),
                locked: !!(th && th.controlLocked),
                controllable: th.controllable || 0,
                maxTemp: temps.length ? Math.max.apply(null, temps) : 0,
                channels: chans,
                profile: th.profile || null,
            };
        });
    }

    // pointsToText / parsePoints / curveSvg — редактор кривой (SVG, без библиотек).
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

    function curveSvg(points, minDuty, maxDuty, currentTemp) {
        var w = 360, h = 150, pad = 10;
        var lo = 20, hi = 100;
        (points || []).forEach(function (p) {
            if (p.tempC < lo) { lo = p.tempC; }
            if (p.tempC > hi) { hi = p.tempC; }
        });
        if (hi - lo < 10) { hi = lo + 10; }
        var minY = Math.max(1, minDuty || 1), maxY = Math.max(minY, maxDuty || 100);
        var x = function (tempC) { return pad + (tempC - lo) * (w - 2 * pad) / (hi - lo); };
        var y = function (duty) { return h - pad - (duty - minY) * (h - 2 * pad) / Math.max(1, maxY - minY); };
        var coords = (points || []).map(function (p) { return x(p.tempC) + ',' + y(p.duty); }).join(' ');
        var dots = (points || []).map(function (p) {
            return '<circle cx="' + x(p.tempC) + '" cy="' + y(p.duty) + '" r="3" fill="var(--primary, #4a9eff)"></circle>';
        }).join('');
        var marker = '';
        if (typeof currentTemp === 'number' && currentTemp > 0) {
            marker = '<line x1="' + x(currentTemp) + '" y1="' + pad + '" x2="' + x(currentTemp) + '" y2="' + (h - pad) +
                '" stroke="var(--danger, #d9534f)" stroke-width="1" stroke-dasharray="3 3"></line>' +
                '<text x="' + (x(currentTemp) + 3) + '" y="' + (pad + 10) + '" fill="var(--danger, #d9534f)" font-size="10">' + currentTemp + ' °C</text>';
        }
        return '<svg id="thermalHostCurveSvg" width="' + w + '" height="' + h + '" viewBox="0 0 ' + w + ' ' + h + '" ' +
            'style="background:var(--bg-secondary);border:1px solid var(--border-color);border-radius:4px;display:block;">' +
            '<polyline fill="none" stroke="var(--primary, #4a9eff)" stroke-width="2" points="' + coords + '"></polyline>' +
            dots + marker + '</svg>';
    }

    var state = { data: null, openHost: '', hint: '', busy: false, profile: null };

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
                return '<span class="chip" style="display:inline-block;padding:2px 6px;margin:2px;border:1px solid var(--border-color);border-radius:4px;font-size:var(--font-size-xs);">' +
                    esc(b.id) + (b.type ? ' · ' + esc(b.type) : '') + (b.role ? ' · ' + esc(b.role) : '') + '</span>';
            }).join('');
            var status = !r.hasAgent
                ? esc(t('thermal.no_agent', 'агент на хосте не найден — управление обдувом недоступно'))
                : (r.agentError
                    ? esc(t('thermal.agent_error', 'агент ответил ошибкой: ')) + esc(r.agentError)
                    : esc(t('thermal.channels', 'каналов: ')) + r.channels.length + ' · ' + esc(t('thermal.controllable', 'управляемых: ')) + r.controllable +
                      (r.maxTemp ? ' · ' + r.maxTemp + ' °C' : '') + (r.locked ? ' · ' + esc(t('thermal.locked', 'управление заперто токеном')) : ''));
            return '<div class="card" style="margin-bottom:10px;" data-host="' + esc(r.host) + '">' +
                '<div class="card-header" style="display:flex;justify-content:space-between;align-items:center;gap:8px;flex-wrap:wrap;">' +
                '<h3 style="margin:0;"><i class="fas fa-server section-icon-i"></i> ' + esc(r.host) + '</h3>' +
                '<div><button type="button" class="btn btn-secondary" data-thermal-open="' + esc(r.host) + '"' + (r.hasAgent ? '' : ' disabled') + '>' +
                esc(t('thermal.open', 'Обдув')) + '</button></div></div>' +
                '<div class="card-body" style="padding-top:6px;">' +
                '<div style="margin-bottom:6px;">' + chips + '</div>' +
                '<div style="font-size:var(--font-size-xs);color:var(--text-muted);">' + status + '</div>' +
                '</div></div>';
        }).join('') + (state.hint ? '<div class="bm-hint">' + esc(state.hint) + '</div>' : '');
    }

    function openModal(host) {
        var rows = hostRows(state.data);
        var row = rows.filter(function (r) { return r.host === host; })[0];
        if (!row) { return; }
        state.openHost = host;
        var p = row.profile || { name: 'default', points: [{ tempC: 40, duty: 30 }, { tempC: 85, duty: 100 }], minDuty: 25, maxDuty: 100, stepLimit: 15, hysteresisC: 3 };
        var overlay = document.createElement('div');
        overlay.id = 'thermalHostModal';
        overlay.style.cssText = 'position:fixed;inset:0;background:rgba(0,0,0,.55);z-index:9999;display:flex;align-items:center;justify-content:center;';
        overlay.innerHTML = '<div style="background:var(--bg-primary,#1b1f24);border:1px solid var(--border-color);border-radius:8px;padding:14px;max-width:640px;width:92%;">' +
            '<div style="display:flex;justify-content:space-between;align-items:center;margin-bottom:8px;">' +
            '<strong>' + esc(t('thermal.title', 'Обдув хоста')) + ' ' + esc(host) + '</strong>' +
            '<button type="button" class="btn btn-secondary" id="thermalHostClose">✕</button></div>' +
            '<div id="thermalHostCurve">' + curveSvg(p.points, p.minDuty, p.maxDuty, row.maxTemp) + '</div>' +
            '<div style="display:flex;gap:8px;flex-wrap:wrap;margin-top:8px;align-items:center;">' +
            '<label style="font-size:var(--font-size-xs);">' + esc(t('thermal.points', 'точки «темп:обороты»')) +
            ' <input type="text" id="thermalHostPoints" class="form-control" style="width:260px;" value="' + esc(pointsToText(p.points)) + '"></label>' +
            '<label style="font-size:var(--font-size-xs);">min <input type="number" id="thermalHostMin" class="form-control" style="width:64px;" min="1" max="100" value="' + esc(p.minDuty) + '"></label>' +
            '<label style="font-size:var(--font-size-xs);">max <input type="number" id="thermalHostMax" class="form-control" style="width:64px;" min="1" max="100" value="' + esc(p.maxDuty) + '"></label>' +
            '<label style="font-size:var(--font-size-xs);">' + esc(t('thermal.step', 'шаг')) + ' <input type="number" id="thermalHostStep" class="form-control" style="width:64px;" min="0" max="100" value="' + esc(p.stepLimit) + '"></label>' +
            '<label style="font-size:var(--font-size-xs);">' + esc(t('thermal.hyst', 'гист.')) + ' <input type="number" id="thermalHostHyst" class="form-control" style="width:64px;" min="0" max="30" value="' + esc(p.hysteresisC) + '"></label>' +
            '<button type="button" class="btn btn-secondary" id="thermalHostSaveProfile">' + esc(t('thermal.save_profile', 'Сохранить профиль')) + '</button>' +
            '</div>' +
            '<div style="display:flex;gap:8px;flex-wrap:wrap;margin-top:8px;align-items:center;">' +
            '<label style="font-size:var(--font-size-xs);">' + esc(t('thermal.duty', 'обороты, %')) +
            ' <input type="number" id="thermalHostDuty" class="form-control" style="width:80px;" min="1" max="100" value="60"></label>' +
            '<button type="button" class="btn btn-primary" id="thermalHostApply">' + esc(t('thermal.apply', 'Применить')) + '</button>' +
            '<button type="button" class="btn btn-secondary" id="thermalHostRestore">' + esc(t('thermal.restore', 'Вернуть автоматику')) + '</button>' +
            '</div>' +
            '<div id="thermalHostHint" style="margin-top:8px;color:var(--warning, #e0a030);font-size:var(--font-size-xs);">' + esc(state.hint || '') + '</div>' +
            '</div>';
        document.body.appendChild(overlay);
        overlay.addEventListener('click', function (ev) {
            var t = ev.target;
            if (t.id === 'thermalHostClose' || t === overlay) { closeModal(); return; }
            if (t.id === 'thermalHostApply') { applyDuty(host); return; }
            if (t.id === 'thermalHostRestore') { restoreAuto(host); return; }
            if (t.id === 'thermalHostSaveProfile') { saveProfile(host); return; }
        });
        var pts = document.getElementById('thermalHostPoints');
        if (pts) {
            pts.addEventListener('input', function () {
                var parsed = parsePoints(pts.value).filter(function (x) { return !x.error; });
                var host2 = document.getElementById('thermalHostCurve');
                if (host2) { host2.innerHTML = curveSvg(parsed, 25, 100, row.maxTemp); }
            });
        }
    }

    function closeModal() {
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
        state.busy = true;
        return req('POST', API + '/' + encodeURIComponent(host) + '/apply', { duty: duty }).then(function (resp) {
            state.busy = false;
            var applied = (resp && resp.applied) || [];
            modalHint(t('thermal.applied', 'применено: ') + applied.join(', ') + (resp && resp.duty ? ' (' + resp.duty + ' %)' : ''));
            return load();
        }).catch(function (err) {
            state.busy = false;
            modalHint(t('thermal.failed', 'не применено: ') + ((err && err.message) || err));
        });
    }

    function restoreAuto(host) {
        state.busy = true;
        return req('POST', API + '/' + encodeURIComponent(host) + '/restore', {}).then(function (resp) {
            state.busy = false;
            modalHint(t('thermal.restored', 'автоматика возвращена: ') + ((resp && resp.restored) || []).join(', '));
            return load();
        }).catch(function (err) {
            state.busy = false;
            modalHint(t('thermal.failed', 'не применено: ') + ((err && err.message) || err));
        });
    }

    function saveProfile(host) {
        var text = (document.getElementById('thermalHostPoints') || {}).value || '';
        var points = parsePoints(text);
        var bad = points.filter(function (p) { return p.error; });
        if (bad.length) { modalHint(t('thermal.bad_point', 'профиль не сохранён: ') + bad[0].error); return Promise.resolve(false); }
        var num = function (id, fallback) {
            var v = parseInt((document.getElementById(id) || {}).value, 10);
            return isNaN(v) ? fallback : v;
        };
        var profile = {
            name: 'ui',
            points: points.slice().sort(function (a, b) { return a.tempC - b.tempC; }),
            minDuty: num('thermalHostMin', 25),
            maxDuty: num('thermalHostMax', 100),
            stepLimit: num('thermalHostStep', 0),
            hysteresisC: num('thermalHostHyst', 0),
        };
        if (!(profile.minDuty >= 1)) { modalHint(t('thermal.bad_min', 'minDuty должен быть 1..100 (0 % останавливает вентилятор)')); return Promise.resolve(false); }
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
            var t = ev.target;
            if (t && t.getAttribute) {
                var host = t.getAttribute('data-thermal-open');
                if (host) { openModal(host); }
            }
        });
        load();
        return true;
    }

    window.ThermalHosts = {
        mount: mount, load: load, render: render, openModal: openModal, closeModal: closeModal,
        hostRows: hostRows, parsePoints: parsePoints, curveSvg: curveSvg, pointsToText: pointsToText,
        applyDuty: applyDuty, restoreAuto: restoreAuto, saveProfile: saveProfile,
        _state: state,
    };

    if (typeof document !== 'undefined' && document.addEventListener) {
        document.addEventListener('DOMContentLoaded', mount);
    }
})();
