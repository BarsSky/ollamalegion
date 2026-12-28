/**
 * gguf-renderer-list.js — Left panel: registered backends list.
 *
 * R57.5c (2026-09-03): extracted from webui/js/modules/gguf-renderer.js.
 *
 * Содержит функции рендеринга ЛЕВОЙ ПАНЕЛИ GGUF tab:
 *   - renderBackendsPanel() — обёртка панели (header + list + footer)
 *   - renderBackendsList()  — рендерит каждый бэкенд как карточку
 *   - updateBackendsList()  — обновляет DOM списка без полного rerender
 *
 * Зависимости (должны быть загружены раньше):
 *   - window.GgufModule.state (from gguf-renderer-state.js)
 *   - window.GgufModule.visibleBackends() (from gguf-renderer-state.js)
 *   - window.Utils.escapeHtml (from utils.js)
 *   - window.I18N.t (from i18n/index.js)
 *   - window.GgufModule._ (I18N helper)
 *
 * Загружается ДО gguf-renderer.js (в defer-цепочке).
 */
(function() {
    'use strict';

    const M = (window.GgufModule = window.GgufModule || {});

    M.renderBackendsPanel = function() {
        const state = M.state;
        return '' +
            '<aside class="gguf-backends-panel">' +
                '<div class="gguf-backends-panel-header">' +
                    '<h3><i class="fas fa-network-wired"></i> ' + M._('gguf.registered_backends') + '</h3>' +
                    '<button class="gguf-link-button" id="ggufRefreshBackends" title="' + M._('gguf.refresh_backend') + '"><i class="fas fa-sync"></i></button>' +
                '</div>' +
                '<div class="gguf-backend-list" id="ggufBackendList">' +
                    M.renderBackendsList() +
                '</div>' +
                '<div style="margin-top:auto;padding-top:8px;border-top:1px solid var(--border);">' +
                    '<label style="display:flex;align-items:center;gap:6px;padding:6px 4px;font-size:var(--font-size-xs);cursor:pointer;margin-bottom:8px;">' +
                        '<input type="checkbox" id="ggufShowUnhealthy" ' + (state.showUnhealthy ? 'checked' : '') + '>' +
                        '<span>' + M._('gguf.show_unhealthy', 'Показать недоступные') + '</span>' +
                    '</label>' +
                    '<button class="btn btn-sm btn-secondary" id="ggufOpenConnectModal" style="width:100%;justify-content:center;">' +
                        '<i class="fas fa-plug"></i> ' + M._('gguf.alternate_url_btn') +
                    '</button>' +
                '</div>' +
            '</aside>';
    };

    // backendMemoryLine — занято/свободно VRAM узла (R808).
    //
    // Цвет по заполнению: ≥95 % — красный (карта кончилась), ≥80 % — жёлтый.
    // Для донора это ГЛАВНОЕ число: он отдаёт мастеру свободную VRAM, поэтому
    // «349/8151 МБ, свободно 7551» сразу отвечает на вопрос, будет ли раскладка.
    function backendMemoryLine(b) {
        const g = b && b.gpu ? b.gpu : null;
        if (!g || !g.memoryTotal) return '';
        const used = Math.round(g.memoryUsed || 0);
        const total = Math.round(g.memoryTotal || 0);
        const free = Math.max(0, total - used);
        const pct = total > 0 ? Math.round(used * 100 / total) : 0;
        const color = pct >= 95 ? 'var(--danger,#d9534f)'
            : (pct >= 80 ? 'var(--warning,#e0a030)' : 'var(--text-secondary,#9aa4b2)');
        return '<div class="gguf-backend-item-meta" style="margin-top:2px">' +
            '<span style="color:' + color + ';font-family:monospace;font-size:var(--font-size-xs)" ' +
            'title="' + Utils.escapeHtml(M._('gguf.backend_vram_title',
                'Занято / всего VRAM узла; свободно — сколько достанется мастеру по RPC')) + '">' +
            Utils.escapeHtml(M._('gguf.backend_vram_line',
                { used: used, total: total, free: free })) + '</span></div>';
    }

    // backendDonorLine — роль донора и признак «занят своими моделями» (R808).
    //
    // Донор по контракту своих моделей не грузит: его VRAM целиком идёт мастеру.
    // Если он всё-таки держит копии, это нарушение роли — показываем
    // предупреждением (решение оператора: выгрузить или снять роль).
    function backendDonorLine(b, all) {
        if (typeof Utils === 'undefined' || typeof Utils.donorMark !== 'function') return '';
        const dm = Utils.donorMark(b, all);
        if (!dm) return '';
        const label = dm.master
            ? '⛓ ' + M._('backends.donor_badge', { master: dm.master })
            : '⛓ ' + M._('backends.donor_badge_no_master');
        let html = '<div style="margin-top:3px;display:flex;gap:4px;flex-wrap:wrap;align-items:center">' +
            '<span class="badge badge-info" style="font-size:var(--font-size-xs);padding:2px 6px">' +
            Utils.escapeHtml(label) + '</span>';
        if (dm.ownCopies && dm.ownCopies.length > 0) {
            html += '<span class="badge badge-warning" title="' + Utils.escapeHtml(dm.ownCopies.join(', ')) + '" ' +
                'style="font-size:var(--font-size-xs);padding:2px 6px">' +
                Utils.escapeHtml(M._('gguf.donor_busy', { count: dm.ownCopies.length })) + '</span>';
        } else {
            html += '<span class="form-hint" style="font-size:var(--font-size-xs)">' +
                Utils.escapeHtml(M._('gguf.donor_free')) + '</span>';
        }
        return html + '</div>';
    }
    M.renderBackendsList = function() {
        const state = M.state;
        if (!state.backendDataLoaded) {
            return '<div class="gguf-empty-state">' + M._('gguf.loading_backends') + '</div>';
        }
        var visible = M.visibleBackends();
        if (!visible || visible.length === 0) {
            return '<div class="gguf-empty-state">' + M._('gguf.no_registered_backends') + '</div>';
        }
        return visible.map(function (b) {
            return M.renderBackendItem(b);
        }).join('');
    };

    // R909 stage 3: item-разметка вынесена в чистую функцию. Keyed Preact-остров
    // (webui/src/modern) рендерит каждый backend отдельным узлом с key=id, а
    // legacy-fallback продолжает собирать полный список через renderBackendsItem.
    M.renderBackendItem = function(b) {
        var parts = M.renderBackendItemParts(b);
        return '<div class="' + parts.className + '" data-backend-id="' +
            window.Utils.escapeHtml(parts.id) + '">' + parts.innerHtml + '</div>';
    };

    M.renderBackendItemParts = function(b) {
        const state = M.state;
        {
            const isActive = state.selectedBackendId === b.id;
            const statusClass = b.status === 'healthy' ? 'connected' :
                (b.status === 'offline' ? 'disconnected' : 'warn');
            const statusLabel = b.status === 'healthy' ? M._('gguf.backend_healthy') :
                (b.status === 'offline' ? M._('gguf.backend_unreachable') : (b.status || '-'));
            const modelCount = (b.models && b.models.length) || 0;
            // Sidebar loading indicator (Issue: «отображение состояния загрузки»).
            // Если у бэкенда есть модели в state.loadingModels, показываем их под именем
            // со спиннером и elapsed-таймером: «⟳ Загружается model-name 12s».
            let loadingHtml = '';
            const loadingArr = (state.loadingModels && state.loadingModels[b.id]) || [];
            // Состояние выгрузки в сайдбаре (2026-10-03): та же логика, что у
            // загрузки — на больших моделях выгрузка идёт десятки секунд, и
            // список бэкендов должен это показывать, а не молчать.
            const unloadingArr = (state.unloadingModels && state.unloadingModels[b.id]) || [];
            if (unloadingArr.length > 0) {
                loadingHtml += unloadingArr.map(function(um) {
                    const elapsedSec = Math.max(0, Math.floor((Date.now() - (Number(um.startedAt) || Date.now())) / 1000));
                    const elapsedLabel = elapsedSec < 60
                        ? elapsedSec + 's'
                        : Math.floor(elapsedSec / 60) + 'm ' + (elapsedSec % 60) + 's';
                    const stateLabel = M._('gguf.unloading', 'Выгружается…');
                    return '<div class="gguf-backend-unloading-row" style="display:flex;align-items:center;gap:6px;margin-top:4px;padding:3px 6px;background:rgba(224,160,48,0.10);border-radius:4px;font-size:var(--font-size-xs);color:var(--warning,#e0a030);" title="' + window.Utils.escapeHtml(um.name) + '">' +
                        '<i class="fas fa-spinner fa-spin" style="font-size:var(--font-size-xs);flex-shrink:0;"></i>' +
                        '<span style="flex:1;overflow:hidden;text-overflow:ellipsis;white-space:nowrap;">' +
                            window.Utils.escapeHtml(stateLabel) + ': ' + window.Utils.escapeHtml(um.name) +
                        '</span>' +
                        '<span style="font-family:monospace;font-size:var(--font-size-xs);opacity:0.85;">' + elapsedLabel + '</span>' +
                    '</div>';
                }).join('');
            }
            if (loadingArr.length > 0) {
                loadingHtml = loadingArr.map(function (lm) {
                    // R395: у ошибки счётчик времени замораживаем (не показываем):
                    // растущее «Загрузка… 47s» после падения выглядело как вечная
                    // загрузка, хотя работа уже кончилась.
                    const isError = lm.state === 'error' || lm.state === 'failed';
                    const startedAt = lm.loadingStartedAt ? new Date(lm.loadingStartedAt).getTime() : Date.now();
                    const elapsedMs = (lm.elapsedMs && lm.elapsedMs > 0)
                        ? lm.elapsedMs
                        : (Date.now() - startedAt);
                    const elapsedSec = Math.max(0, Math.floor(elapsedMs / 1000));
                    let elapsedLabel;
                    if (elapsedSec < 60) elapsedLabel = elapsedSec + 's';
                    else elapsedLabel = Math.floor(elapsedSec / 60) + 'm ' + (elapsedSec % 60) + 's';
                    let stateIcon, stateColor, stateLabel;
                    if (isError) {
                        stateIcon = 'fa-times-circle';
                        stateColor = 'var(--danger, #d9534f)';
                        stateLabel = M._('gguf.load_error_short') || 'Load error';
                    } else {
                        stateIcon = 'fa-spinner fa-spin';
                        stateColor = 'var(--accent, #4a9eff)';
                        stateLabel = M._('gguf.loading_indicator') || 'Loading';
                    }
                    return '<div class="gguf-backend-loading-row" style="display:flex;align-items:center;gap:6px;margin-top:4px;padding:3px 6px;background:rgba(74,158,255,0.08);border-radius:4px;font-size:var(--font-size-xs);color:' + stateColor + ';" title="' + window.Utils.escapeHtml(lm.name) + '">' +
                        '<i class="fas ' + stateIcon + '" style="font-size:var(--font-size-xs);flex-shrink:0;"></i>' +
                        '<span style="flex:1;overflow:hidden;text-overflow:ellipsis;white-space:nowrap;">' +
                            stateLabel + ': ' + window.Utils.escapeHtml(lm.name) +
                        '</span>' +
                        (isError ? '' : '<span style="font-family:monospace;font-size:var(--font-size-xs);opacity:0.85;">' + elapsedLabel + '</span>') +
                    '</div>';
                }).join('');
            }
            return {
                id: String(b.id),
                className: 'gguf-backend-item ' + (isActive ? 'active' : ''),
                innerHtml:
                    '<div class="gguf-backend-item-header">' +
                        '<span class="gguf-status-dot ' + statusClass + '"></span>' +
                        '<span style="flex:1;overflow:hidden;text-overflow:ellipsis;white-space:nowrap;">' + window.Utils.escapeHtml(b.id) + '</span>' +
                        '<span class="badge" style="background:var(--llamacpp-badge);font-size:var(--font-size-xs);padding:2px 6px;">cpp</span>' +
                    '</div>' +
                    '<div class="gguf-backend-item-meta">' +
                        '<span class="gguf-backend-item-status">' + statusLabel + '</span>' +
                        '<span><i class="fas fa-cube"></i> ' + modelCount + '</span>' +
                    '</div>' +
                    // R808: память узла и роль донора — в ЛЕВОМ списке.
                    //
                    // Живая претензия: у донора в списке было видно только КОЛИЧЕСТВО
                    // моделей, и когда он занят — по этой панели понять нельзя было.
                    // «Занят» у донора означает не его модели, а отданную мастеру VRAM:
                    // без строки памяти и роли «кто кому» оператор шёл на другую вкладку.
                    backendMemoryLine(b) +
                    backendDonorLine(b, state.registeredBackends) +
                    (loadingHtml ? '<div class="gguf-backend-loading-list">' + loadingHtml + '</div>' : '')
            };
        }
    };
})();
