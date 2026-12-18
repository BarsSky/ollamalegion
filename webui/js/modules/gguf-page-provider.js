/**
 * gguf-page-provider.js — провайдер обновления для страницы «GGUF модели».
 *
 * ЗАЧЕМ ОТДЕЛЬНЫЙ ФАЙЛ, А НЕ СТРОКА В gguf-renderer-refresh.js: тот модуль —
 * часть рендерера GGUF и грузится в его собственном порядке; здесь же только
 * регистрация в общем реестре (data-refresh.js), чтобы кнопка/индикатор в шапке
 * приложения обновляли и список GGUF, а не только cluster state.
 *
 * ЧТО ОБНОВЛЯЕТ: список бэкендов и локальных моделей, панель деталей и активные
 * загрузки (те же функции, что и у внутренних поллингов рендерера — правила не
 * дублируются, второй источник правды не появляется).
 *
 * R493 (2026-11-17) — ДВА ДЕФЕКТА, которые здесь закрыты.
 *
 * 1. РЕГИСТРАЦИЯ ЗАВИСЕЛА ОТ ПОРЯДКА СКРИПТОВ. `register()` возвращал false,
 *    если `window.GgufModule` ещё не существует, и больше не вызывался ни разу
 *    (единственная повторная попытка — DOMContentLoaded). Порядок defer-скриптов
 *    сейчас правильный, но это хрупко: любая перестановка тегов молча оставляла
 *    страницу GGUF без провайдера — «кнопка в шапке не обновляет GGUF», ровно
 *    как в жалобе оператора. Теперь провайдер резолвит функции В МОМЕНТ ВЫЗОВА:
 *    регистрация не зависит от того, кто загрузился первым.
 *
 * 2. ПЕРЕРИСОВКА ПОВЕРХ ВВОДА. Провайдера теперь вызывает не только кнопка, но
 *    и авто-обновление (раз в REFRESH_INTERVAL, см. app.js →
 *    startPeriodicRefresh). `refreshDetail` перерисовывает панель целиком,
 *    поэтому тик посреди ввода в поле «Параметры модели» стирал бы набранное.
 *    Пока фокус внутри панели деталей — детали не перерисовываем (список
 *    бэкендов и загрузки обновляем: они не мешают вводу).
 *
 * R689 (2026-11-23): ЗАСЛОН ПО ФОКУСУ СНЯТ С ЗАПРОСА, ОСТАЛСЯ НА DOM.
 *
 * ЖИВАЯ ЖАЛОБА (дословно): «Когда же есть фокус на поле для ввода, то обновления
 * скачками пропадают, и не понятно, обновляется ли статус». Так и было: пока
 * фокус в поле, провайдер не звал refreshDetail вовсе — данные панели не
 * запрашивались (замер на стенде: 0 запросов GET /api/v1/backends/<id> за 20 с
 * с фокусом в поле), индикатор свежести в шапке честно показывал, что данные
 * устарели на 21 с, и оператор не мог понять, работает ли обновление вообще.
 * С R909 follow-up запрос данных идёт ВСЕГДА, а keyed detail shell сам держит
 * поля формы. Оператору свежесть видна строкой #ggufAutoStatus.
 *
 * ЭКСПОРТ: window.GgufPageProvider = { register, _isTypingInDetail }.
 */
(function () {
    'use strict';

    var registered = false;

    /** Панель деталей (её и перерисовывает refreshDetail). */
    function detailPanel() {
        if (typeof document === 'undefined' || !document.getElementById) return null;
        return document.getElementById('ggufDetailPanel');
    }

    /**
     * _isTypingInDetail — оператор редактирует что-то внутри панели деталей.
     *
     * R689: НЕ гейт обновления — раньше по этому признаку провайдер не звал
     * refreshDetail, и данные панели «замирали» вместе с фокусом. Оставлен как
     * диагностический предикат (живая проверка и тест отличают «фокус в поле» от
     * «фокуса нет»); DOM панели держит keyed shell, а не focus-guard.
     *
     * Проверяем именно фокус (activeElement), а не «в панели есть input»: поля
     * там есть всегда, а перерисовка мешает только во время ввода.
     */
    function _isTypingInDetail() {
        var panel = detailPanel();
        var active = (typeof document !== 'undefined') ? document.activeElement : null;
        if (!panel || !active || typeof panel.contains !== 'function') return false;
        if (!panel.contains(active)) return false;
        var tag = String(active.tagName || '').toUpperCase();
        return tag === 'INPUT' || tag === 'TEXTAREA' || tag === 'SELECT' || active.isContentEditable === true;
    }

    function register() {
        if (registered) return true;
        if (!window.DataRefresh || typeof window.DataRefresh.register !== 'function') return false;
        registered = true;
        window.DataRefresh.register('gguf', function () {
            // Функции рендерера берём в момент вызова: страница могла ещё не
            // загрузиться на момент регистрации (см. дефект 1 в шапке файла).
            var M = window.GgufModule || {};
            var jobs = [];
            if (typeof M.refreshBackends === 'function') {
                jobs.push(Promise.resolve(M.refreshBackends()));
            }
            // R909 follow-up: {auto:true} больше не включает focus-guard —
            // данные (state) обновляются как обычно, а DOM keyed-панели
            // переживает проход; legacy-fallback пересобирается.
            //
            // R689: запрос выполняется ВСЕГДА, в том числе когда фокус в поле
            // (см. блок «ЗАСЛОН ПО ФОКУСУ СНЯТ С ЗАПРОСА» в шапке файла):
            // остановлен только перерисовка, данные обязаны идти.
            if (typeof M.refreshDetail === 'function') {
                jobs.push(Promise.resolve(M.refreshDetail({ auto: true })));
            }
            if (typeof M.refreshActiveDownloads === 'function') {
                jobs.push(Promise.resolve(M.refreshActiveDownloads()));
            }
            return Promise.all(jobs).then(function (results) {
                // R689: проход дошёл до конца — данные обновлены. Строка над
                // панелью показывает это число, пока перерисовка отложена.
                var S = window.GgufRefreshStatus;
                if (S && typeof S.noteSuccess === 'function') S.noteSuccess();
                return results;
            });
        });
        return true;
    }

    window.GgufPageProvider = { register: register, _isTypingInDetail: _isTypingInDetail };

    // Регистрируемся сразу (файл мог загрузиться ПОСЛЕ DOMContentLoaded —
    // например, при динамической подгрузке модулей) и повторяем на
    // DOMContentLoaded: к тому моменту оживает реестр data-refresh.js.
    // Обе попытки идемпотентны.
    register();
    if (typeof document !== 'undefined' && document.addEventListener) {
        document.addEventListener('DOMContentLoaded', register);
    }
})();
