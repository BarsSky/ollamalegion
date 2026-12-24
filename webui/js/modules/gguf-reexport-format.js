/**
 * gguf-reexport-format.js — чистые форматтеры блока «Ре-экспорт GGUF».
 * Вынесены из gguf-reexport.js, чтобы боевой модуль оставался ниже порога
 * читаемости R628; не зависят от состояния и тестируются через
 * window.GgufReexportFormat.
 */
(function () {
    'use strict';

    /** formatBytes — размер в человеческом виде (МиБ/ГиБ, а не миллионы цифр). */
    function formatBytes(bytes) {
        var n = Number(bytes) || 0;
        if (n <= 0) return '0';
        var gb = n / (1024 * 1024 * 1024);
        if (gb >= 1) return gb.toFixed(gb >= 10 ? 1 : 2) + ' GiB';
        var mb = n / (1024 * 1024);
        if (mb >= 1) return mb.toFixed(0) + ' MiB';
        return (n / 1024).toFixed(1) + ' KiB';
    }

    /** formatDuration — мм:сс для итога задачи. */
    function formatDuration(ms) {
        var total = Math.max(0, Math.round((Number(ms) || 0) / 1000));
        var m = Math.floor(total / 60);
        var s = total % 60;
        return (m > 0 ? m + 'm ' : '') + s + 's';
    }

    window.GgufReexportFormat = { formatBytes: formatBytes, formatDuration: formatDuration };
})();
