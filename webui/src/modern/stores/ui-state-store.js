/**
 * R909 UI-state store — UI-only выбор/раскрытие, переживающий reload вкладки.
 *
 * Серверные данные живут в Query/store, а «какие строки раскрыты» и «какие
 * поля логов открыты» — это UI-состояние. Храним его в sessionStorage: ключи
 * стабильны (backend.id / лог-хеш), поэтому опрос, смена страницы и F5
 * возвращают тот же раскрытый набор. При недоступном sessionStorage остаётся
 * in-memory fallback.
 */
const PREFIX = 'ollamalegion.ui.v1.';
const memory = new Map();

function getStorage() {
    try {
        if (typeof sessionStorage !== 'undefined') return sessionStorage;
    } catch (e) { /* приватный режим или sandbox */ }
    return null;
}

function load(key) {
    try {
        const storage = getStorage();
        const raw = storage ? storage.getItem(key) : null;
        if (raw) {
            const parsed = JSON.parse(raw);
            if (Array.isArray(parsed)) return parsed.map(String);
        }
    } catch (e) { /* повреждённое значение — начнём с пустого */ }
    const fallback = memory.get(key);
    return Array.isArray(fallback) ? fallback.slice() : [];
}

function save(key, values) {
    const copy = values.slice();
    memory.set(key, copy);
    try {
        const storage = getStorage();
        if (storage) storage.setItem(key, JSON.stringify(copy));
    } catch (e) { /* UI-состояние не критичнее работы страницы */ }
}

export function createPersistentSet(scope) {
    const key = PREFIX + String(scope || 'default');
    let values = new Set(load(key));
    const listeners = new Set();

    function emit() {
        listeners.forEach(function (listener) {
            try { listener(); } catch (e) { /* один подписчик не ломает остальных */ }
        });
    }

    function commit(next) {
        values = next;
        save(key, Array.from(values));
        emit();
    }

    return {
        values() {
            return values;
        },
        has(id) {
            return values.has(String(id));
        },
        add(id) {
            const value = String(id);
            if (values.has(value)) return;
            const next = new Set(values);
            next.add(value);
            commit(next);
        },
        remove(id) {
            const value = String(id);
            if (!values.has(value)) return;
            const next = new Set(values);
            next.delete(value);
            commit(next);
        },
        toggle(id) {
            const value = String(id);
            const next = new Set(values);
            if (next.has(value)) next.delete(value); else next.add(value);
            commit(next);
        },
        clear() {
            if (!values.size) return;
            commit(new Set());
        },
        subscribe(listener) {
            listeners.add(listener);
            return function () { listeners.delete(listener); };
        },
    };
}
