// gguf-settings-form-store.js — R909 stage 3: снимок формы настроек бэкенда GGUF
// для keyed Preact-острова. Legacy-модуль отдаёт готовый HTML (секции), стор
// лишь сообщает, что пора перерисовать keyed-секции и статус загрузки.
export function createGgufSettingsFormStore() {
    let state = { backendId: '', formHtml: '', statusHtml: '' };
    const listeners = new Set();

    function emit() {
        listeners.forEach(function (fn) {
            try { fn(); } catch (e) { /* подписчик не должен ломать рендер */ }
        });
    }

    return {
        getState() {
            return state;
        },
        // begin — начать загрузку. Если это другой backend, старую форму не
        // показываем (иначе на мгновение видны чужие настройки).
        begin(backendId, statusHtml) {
            const id = String(backendId || '');
            const changed = id !== state.backendId;
            state = {
                backendId: id,
                formHtml: changed ? '' : state.formHtml,
                statusHtml: String(statusHtml || ''),
            };
            emit();
        },
        setStatus(statusHtml) {
            state = {
                backendId: state.backendId,
                formHtml: state.formHtml,
                statusHtml: String(statusHtml || ''),
            };
            emit();
        },
        setForm(backendId, formHtml) {
            state = {
                backendId: String(backendId || ''),
                formHtml: String(formHtml || ''),
                statusHtml: '',
            };
            emit();
        },
        clear() {
            state = { backendId: '', formHtml: '', statusHtml: '' };
            emit();
        },
        subscribe(fn) {
            listeners.add(fn);
            return function () { listeners.delete(fn); };
        },
    };
}
