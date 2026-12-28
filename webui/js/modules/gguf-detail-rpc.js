// gguf-detail-rpc.js — R1252: RPC server state, layout peers and link-speed
// measurement extracted from gguf-detail-settings.js to keep the settings
// module below the R628 giant-file threshold. Behaviour is unchanged.
(function () {
    'use strict';

    window.GgufDetailRpc = function (ctx) {
        var Utils = ctx.Utils;
        var _ = ctx._;
        var formatElapsedShort = ctx.formatElapsedShort;
        var M = ctx.M;

    // renderRpcServerState — ЖИВОЕ состояние узла раскладки (R124, пункт 2).
    //
    // Показываем ФАКТ, а не галочку: процеcc запущен, порт слушается, какой pid,
    // сколько живёт, сколько было перезапусков и ПОЧЕМУ не поднялся. Нет данных
    // (старая сборка cppworker поля не отдаёт) — честно говорим «нет данных»:
    // рисовать «выключено» или «работает» вместо неизвестного нельзя, оператор
    // примет это за состояние.
    function renderRpcServerState(st) {
        if (!st || typeof st !== 'object') {
            return '<span class="gguf-rpc-state-unknown">' +
                Utils.escapeHtml(_('gguf.rpc_server_state_unknown',
                    'нет данных (воркер старой сборки не отдаёт состояние узла)')) + '</span>';
        }
        var bits = [];
        var dot = st.listening ? 'ok' : ((st.running || st.restarting) ? 'warn' : 'off');
        var label = st.listening
            ? _('gguf.rpc_server_running', 'слушает')
            : (st.running
                ? _('gguf.rpc_server_starting', 'порт открывается')
                : (st.restarting
                    ? _('gguf.rpc_server_restarting', 'узел падал, поднимается заново')
                    : _('gguf.rpc_server_stopped', 'остановлен')));
        // R1126: односессионный rpc-server сообщает listening=false, когда занят
        // текущей раскладкой. Итоговый state из worker-лога важнее TCP-пробы:
        // busy - норма, а не «порт открывается/узел недоступен».
        var summary = (st.summary && typeof st.summary === 'object') ? st.summary : null;
        var state = (summary && typeof summary.state === 'string') ? summary.state : '';
        if (state === 'busy') {
            dot = 'ok';
            label = _('gguf.rpc_server_busy', 'занят текущей раскладкой');
        } else if (state === 'idle') {
            dot = 'ok';
            label = _('gguf.rpc_server_idle', 'свободен');
        } else if (state === 'unavailable') {
            dot = 'warn';
            label = _('gguf.rpc_server_unavailable', 'не слушает и нет открытого соединения');
        } else if (state === 'down') {
            dot = 'off';
            label = _('gguf.rpc_server_stopped', 'остановлен');
        } else if (state === 'restarting') {
            dot = 'warn';
            label = _('gguf.rpc_server_restarting', 'узел падал, поднимается заново');
        } else if (state === 'disabled') {
            dot = 'off';
            label = _('gguf.rpc_server_disabled', 'выключен');
        } else if (state === 'unknown') {
            dot = 'warn';
            label = _('gguf.rpc_server_state_unknown_log', 'состояние неизвестно: лог узла обрезан');
        }
        bits.push('<span class="gguf-rpc-state-dot is-' + dot + '"></span>' +
            '<strong>' + Utils.escapeHtml(label) + '</strong>');
        if (summary && typeof summary.openConnections === 'number' && summary.openConnections > 0) {
            bits.push(Utils.escapeHtml(_('gguf.rpc_server_connections', 'открытых соединений')) +
                ': ' + Utils.escapeHtml(String(summary.openConnections)));
        }
        if (st.addr) bits.push('<code>' + Utils.escapeHtml(st.addr) + '</code>');
        if (st.pid) bits.push('pid ' + Utils.escapeHtml(String(st.pid)));
        if (st.uptimeSec) {
            bits.push(Utils.escapeHtml(_('gguf.rpc_server_uptime', 'работает')) + ' ' +
                Utils.escapeHtml(formatElapsedShort(st.uptimeSec * 1000)));
        }
        if (st.restarts) bits.push(Utils.escapeHtml(_('gguf.rpc_server_restarts', 'перезапусков')) + ': ' + st.restarts);
        if (typeof st.restartInMs === 'number' && st.restartInMs >= 0) {
            bits.push(Utils.escapeHtml(_('gguf.rpc_server_restart_in', 'подъём через')) + ' ' +
                Math.max(1, Math.round(st.restartInMs / 1000)) + ' ' +
                Utils.escapeHtml(_('gguf.rpc_server_seconds', 'с')));
        }
        // R172: ЧУЖОЙ узел (отдельный контейнер) — это не «наш процесс»: пусть
        // оператор видит, что гасить его отсюда нельзя.
        if (st.external) bits.push(Utils.escapeHtml(_('gguf.rpc_server_external', 'внешний узел (управляет оператор)')));
        if (st.debug) bits.push(Utils.escapeHtml(_('gguf.rpc_server_debug_on', 'отладка протокола')));
        var html = '<div class="gguf-rpc-state-row">' + bits.join(' · ') + '</div>';
        // R172: ПРИЧИНА прошлой смерти. Клиент раскладки на любую неудачную
        // операцию пишет одно и то же «Remote RPC server crashed or returned
        // malformed response», поэтому exit-статус процесса — единственное, что
        // отличает «сервер разбился» от «сервер ответил false».
        if (st.lastExit) {
            var exitBits = [Utils.escapeHtml(String(st.lastExit))];
            if (st.lastExitPid) exitBits.push('pid ' + Utils.escapeHtml(String(st.lastExitPid)));
            if (st.lastExitAt) exitBits.push(Utils.escapeHtml(formatElapsedShort(Date.now() - Date.parse(st.lastExitAt))) + ' ' +
                Utils.escapeHtml(_('gguf.rpc_server_ago', 'назад')));
            html += '<div class="gguf-rpc-state-exit">' +
                Utils.escapeHtml(_('gguf.rpc_server_last_exit', 'прошлый процесс завершился')) + ': <code>' +
                exitBits.join(' · ') + '</code></div>';
        }
        if (st.lastError) {
            html += '<div class="gguf-rpc-state-error">' + Utils.escapeHtml(st.lastError) + '</div>';
        }
        if (Array.isArray(st.notes) && st.notes.length) {
            html += '<div class="gguf-rpc-state-note">' + Utils.escapeHtml(st.notes.join('; ')) + '</div>';
        }
        // R172: последние строки САМОГО rpc-server (GGML_LOG_ERROR сервера).
        // Свёрнуто: в обычном состоянии оператору они не нужны, а при аварии —
        // это единственное место, где причина названа прямо.
        if (Array.isArray(st.logTail) && st.logTail.length) {
            html += '<details class="gguf-rpc-state-log"><summary>' +
                Utils.escapeHtml(_('gguf.rpc_server_log_tail', 'последние строки узла')) +
                ' (' + st.logTail.length + ')</summary><pre>' +
                Utils.escapeHtml(st.logTail.join('\n')) + '</pre></details>';
        }
        if (st.logDropped) {
            html += '<div class="gguf-rpc-state-note">' +
                Utils.escapeHtml(_('gguf.rpc_server_log_dropped', 'в буфере только хвост лога')) +
                ': ' + st.logLines + ' / +' + st.logDropped + '</div>';
        }
        return html;
    }

    // renderRpcPeers — какие узлы раскладки РЕАЛЬНО отвечают (R125, пункт 3).
    //
    // Живая жалоба оператора: «нехватает метрик для того чтобы понимать какой
    // донор активен». Список узлов как текст этого не показывает: строка в
    // textarea остаётся и когда узел лежит.
    //
    // ЧЕСТНО О ТОМ, ЧЕГО ЗДЕСЬ НЕТ. Показываются доступность (TCP) и задержка
    // соединения. Пропускная способность не измеряется: у rpc-server нет ни
    // ручки здоровья, ни эхо-протокола, и выдавать задержку за «скорость обмена»
    // нельзя. Нет ответа пробника — «не проверялось», а не «не активен».
    function renderRpcPeers(peers) {
        if (!peers || typeof peers !== 'object') {
            return '<small class="form-text gguf-rpc-peers-unknown">' +
                Utils.escapeHtml(_('gguf.rpc_peers_not_checked', 'узлы не проверялись')) + '</small>';
        }
        var list = Array.isArray(peers.servers) ? peers.servers : [];
        if (list.length === 0) {
            return '<small class="form-text">' +
                Utils.escapeHtml(_('gguf.rpc_peers_none',
                    'раскладка не настроена — узлов нет')) + '</small>';
        }
        var rows = list.map(function (p) {
            var ok = !!p.reachable;
            var bits = '<span class="gguf-rpc-state-dot is-' + (ok ? 'ok' : 'off') + '"></span>' +
                '<code>' + Utils.escapeHtml(p.addr || '') + '</code>';
            if (ok) {
                bits += '<span>' + Utils.escapeHtml(_('gguf.rpc_peer_active', 'активен')) + '</span>';
                if (p.latencyMs !== undefined && p.latencyMs !== null) {
                    bits += '<span class="gguf-rpc-peer-latency">' + Utils.escapeHtml(String(p.latencyMs)) + ' ms</span>';
                }
            } else {
                bits += '<span>' + Utils.escapeHtml(_('gguf.rpc_peer_inactive', 'не отвечает')) + '</span>';
                if (p.error) {
                    bits += '<span class="gguf-rpc-peer-error">' + Utils.escapeHtml(p.error) + '</span>';
                }
            }
            return '<div class="gguf-rpc-peer-row">' + bits + '</div>';
        }).join('');
        var summary = '<div class="gguf-rpc-peers-summary">' +
            Utils.escapeHtml(_('gguf.rpc_peers_active', 'активных узлов')) + ': ' +
            Utils.escapeHtml(String(peers.reachable || 0)) + ' / ' + Utils.escapeHtml(String(peers.total || list.length)) +
            '</div>';
        // R129 (пункт 3): измеренная пропускная способность до узлов — только если
        // замер РЕАЛЬНО выполнялся (?bench). Отказ замера показываем причиной:
        // «0 МБ/с» означало бы измеренную нулевую скорость, а это не то же самое.
        var speedRows = '';
        var speed = Array.isArray(peers.linkSpeed) ? peers.linkSpeed : [];
        speed.forEach(function (s) {
            if (s.error) {
                speedRows += '<div class="gguf-rpc-peer-row gguf-rpc-peer-speed">' +
                    '<code>' + Utils.escapeHtml(s.endpoint || '') + '</code>' +
                    '<span class="gguf-rpc-peer-error">' +
                    Utils.escapeHtml(_('gguf.link_speed_failed', 'замер не удался')) + ': ' +
                    Utils.escapeHtml(s.error) + '</span></div>';
                return;
            }
            speedRows += '<div class="gguf-rpc-peer-row gguf-rpc-peer-speed">' +
                '<i class="fas fa-right-left"></i>' +
                '<strong>' + Utils.escapeHtml(String(s.mbps)) + ' ' +
                Utils.escapeHtml(_('gguf.link_speed_unit', 'МБ/с')) + '</strong>' +
                '<span class="gguf-rpc-peer-latency">' +
                Utils.escapeHtml(s.endpoint || '') + ' · ' +
                Utils.escapeHtml(String(s.mb)) + ' ' + Utils.escapeHtml(_('gguf.link_speed_mb', 'МБ за')) + ' ' +
                Utils.escapeHtml(String(s.durationMs)) + ' ms</span></div>';
        });
        if (speedRows) {
            speedRows = '<div class="gguf-rpc-peers-summary">' +
                Utils.escapeHtml(_('gguf.link_speed_title', 'Скорость обмена между машинами (TCP)')) +
                '</div>' + speedRows;
        }
        // R129: замер дорогой (десятки МБ), поэтому только по кнопке.
        var benchBtn = speedRows ? '' :
            '<button class="btn btn-secondary btn-sm gguf-rpc-bench" data-rpc-bench="1" style="margin-top:6px;">' +
                '<i class="fas fa-gauge-high"></i> ' +
                Utils.escapeHtml(_('gguf.link_speed_measure', 'Измерить скорость обмена')) +
            '</button>';
        return summary + rows + speedRows + benchBtn;
    }

    // measureLinkSpeed — R129 (пункт 3): запросить замер до узлов и обновить блок.
    //
    // Замер выполняет ВОРКЕР того бэкенда, чью форму открыли: он измеряет путь до
    // узлов раскладки своими средствами (HTTP-приёмник на узле). UI лишь просит и
    // показывает измеренное — считать «на глазок» здесь нечего.
    async function measureLinkSpeed() {
        var backend = M.currentBackend();
        var host = document.getElementById('ggufOptRpcPeers');
        if (!backend || !host) return false;
        host.innerHTML = '<small class="form-text"><i class="fas fa-spinner fa-spin"></i> ' +
            Utils.escapeHtml(_('gguf.link_speed_measuring', 'Измеряю скорость обмена…')) + '</small>';
        try {
            var res = await window.GgufApi.requestViaBackend(backend.id, '/api/v1/cppworker/rpc-peers?bench=1');
            host.innerHTML = renderRpcPeers(res);
            return true;
        } catch (e) {
            host.innerHTML = '<small class="form-text gguf-rpc-peer-error">' +
                Utils.escapeHtml(_('gguf.link_speed_failed', 'замер не удался')) + ': ' +
                Utils.escapeHtml(e && e.message ? e.message : String(e)) + '</small>';
            return false;
        }
    }

        return {
            renderRpcServerState: renderRpcServerState,
            renderRpcPeers: renderRpcPeers,
            measureLinkSpeed: measureLinkSpeed
        };
    };
})();