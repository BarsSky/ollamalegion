/**
 * gguf-renderer-hf-helpers.js — чистые помощники HF-поиска в правой панели.
 * Вынесены из gguf-renderer-detail-render.js (R1111), чтобы рендерер оставался
 * ниже порога R628. Зависимости — _ / Utils, состояние не хранит.
 */
(function () {
    'use strict';
    function create(deps) {
        var _ = deps._;
        var Utils = deps.Utils;
        var stripGGUF = deps.stripGGUF;
            /**
             * Format bytes as human-readable size (KB, MB, GB, TB).
             */
            function formatBytesShort(bytes) {
                if (!bytes || bytes === 0) return '-';
                var units = ['B', 'KB', 'MB', 'GB', 'TB'];
                var i = Math.floor(Math.log(bytes) / Math.log(1024));
                return (bytes / Math.pow(1024, i)).toFixed(i > 0 ? 1 : 0) + ' ' + units[i];
            }

            /**
             * Empty-state hints shown before the user types anything.
             * Suggestion chips are clickable — handler in gguf-renderer-detail.js sets
             * the input value and triggers a search.
             */
            function renderHfEmptyHints() {
                var suggestions = [
                    { label: 'Qwen3', q: 'Qwen3' },
                    { label: 'Llama-3', q: 'Llama-3' },
                    { label: 'gemma-2', q: 'gemma-2' },
                    { label: 'Mistral', q: 'Mistral' },
                    { label: 'deepseek', q: 'deepseek' }
                ];
                var direct = [
                    { label: 'Qwen/Qwen3-8B-Instruct', q: 'Qwen/Qwen3-8B-Instruct' },
                    { label: 'google/gemma-2-9b-it-GGUF', q: 'google/gemma-2-9b-it-GGUF' }
                ];
                var suggHtml = suggestions.map(function (s) {
                    return '<button class="gguf-suggestion-chip" data-suggestion="' + Utils.escapeHtml(s.q) + '" ' +
                        'style="margin:4px 4px 0 0;padding:4px 10px;border-radius:14px;border:1px solid var(--border);background:var(--bg-secondary);cursor:pointer;font-size:var(--font-size-xs);">' +
                        Utils.escapeHtml(s.label) + '</button>';
                }).join('');
                var directHtml = direct.map(function (d) {
                    return '<button class="gguf-direct-chip" data-direct="' + Utils.escapeHtml(d.q) + '" ' +
                        'style="display:block;width:100%;text-align:left;margin:4px 0;padding:6px 10px;border-radius:6px;border:1px solid var(--border);background:var(--bg-secondary);cursor:pointer;font-family:monospace;font-size:var(--font-size-xs);">' +
                        Utils.escapeHtml(d.label) + '</button>';
                }).join('');
                return '<div class="gguf-empty-state gguf-search-empty" style="padding:12px 4px;">' +
                    '<div style="display:flex;align-items:center;gap:8px;margin-bottom:6px;">' +
                        '<i class="fab fa-huggingface" style="font-size:var(--font-size-lg);color:#ff9a00;"></i>' +
                        '<span style="font-weight:500;">' + Utils.escapeHtml(_('gguf.search_title') || 'HuggingFace Hub') + '</span>' +
                    '</div>' +
                    '<div style="color:var(--text-muted);font-size:var(--font-size-xs);margin-bottom:8px;">' +
                        Utils.escapeHtml(_('gguf.search_hint') || 'Type 2+ chars to search, or paste an org/model id (with "/") to jump straight to its files.') +
                    '</div>' +
                    '<div style="margin-top:10px;">' +
                        '<div style="font-size:var(--font-size-xs);color:var(--text-muted);text-transform:uppercase;letter-spacing:0.5px;margin-bottom:4px;">' +
                            Utils.escapeHtml(_('gguf.popular') || 'Popular') +
                        '</div>' +
                        '<div>' + suggHtml + '</div>' +
                    '</div>' +
                    '<div style="margin-top:12px;">' +
                        '<div style="font-size:var(--font-size-xs);color:var(--text-muted);text-transform:uppercase;letter-spacing:0.5px;margin-bottom:4px;">' +
                            Utils.escapeHtml(_('gguf.direct_link') || 'Or paste org/model id') +
                        '</div>' +
                        '<div>' + directHtml + '</div>' +
                    '</div>' +
                '</div>';
            }

            /**
             * Universal field extractors for HF file records.
             * CppWorker API returns {path, sizeBytes, isGGUF, quantization};
             * raw HF API returns {rfilename, size, ...}.
             */
            function hfFileName(f) { return f.path || f.rfilename || f.filename || f.name || ''; }
            function hfFileSize(f) { return f.sizeBytes || f.size || 0; }
            function hfFileQuant(f) {
                if (f.quantization && f.quantization !== 'unknown') return f.quantization;
                var m = hfFileName(f).toUpperCase().match(/[._-](Q\d[_A-Z]*|F16|F32|FP16|FP32|BF16)[._-]/);
                return m ? m[1] : '';
            }
            function hfIsGgufFile(f) {
                if (f.isGGUF === true) return true;
                if (f.isGGUF === false) return false;
                return /\.gguf$/i.test(hfFileName(f));
            }
    /**
     * R66d (2026-09-23): найти runtime-параметры модели в карте
     * state.runtimeModels.
     *
     * Карта приходит из cppworker (/api/v1/cppworker/config/runtime) с ключом
     * m.name — обычно БЕЗ расширения .gguf. А список загруженных моделей в
     * балансере может содержать и имя файла, и полный путь. Перебираем варианты:
     * точное имя, basename пути, имя без .gguf, basename без .gguf.
     *
     * @param {Object} map — state.runtimeModels
     * @param {string} name — имя из loadedModels
     * @param {string} [path] — путь модели, если есть
     * @returns {Object|null}
     */
        function lookupRuntimeModel(map, name, path) {
        if (!map || typeof map !== 'object') return null;
        var base = path ? String(path).split(/[\\/]/).pop() : '';
        var candidates = [name, base];
        if (typeof stripGGUF === 'function') {
            candidates.push(stripGGUF(name || ''));
            if (base) candidates.push(stripGGUF(base));
        }
        for (var i = 0; i < candidates.length; i++) {
            var key = candidates[i];
            if (key && map[key]) return map[key];
        }
        // Последний шанс: сравнение без учёта регистра и расширения.
        var wanted = (typeof stripGGUF === 'function' ? stripGGUF(name || '') : String(name || '')).toLowerCase();
        if (!wanted) return null;
        var keys = Object.keys(map);
        for (var j = 0; j < keys.length; j++) {
            var norm = (typeof stripGGUF === 'function' ? stripGGUF(keys[j]) : keys[j]).toLowerCase();
            if (norm === wanted) return map[keys[j]];
        }
        return null;
    }


        return {
            formatBytesShort: formatBytesShort,
            renderHfEmptyHints: renderHfEmptyHints,
            hfFileName: hfFileName,
            hfFileSize: hfFileSize,
            hfFileQuant: hfFileQuant,
            hfIsGgufFile: hfIsGgufFile,
            lookupRuntimeModel: lookupRuntimeModel
        };
    }
    window.GgufRendererHfHelpers = { create: create };
})();
