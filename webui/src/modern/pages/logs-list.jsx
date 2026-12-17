/**
 * R909 logs island — системные логи как keyed-список Preact.
 *
 * Legacy-слой по-прежнему принимает WebSocket-поток, фильтры и кнопки
 * экспорта/очистки, но renderLogs() больше не пересобирает #logsContainer.
 * Он передаёт снимок в logs-store.js, а этот компонент обновляет только
 * изменившиеся строки. Состояние раскрытого сообщения/полей и DOM-идентичность
 * строк переживают новые записи и смену поиска.
 */
import { useEffect, useMemo, useState } from 'preact/hooks';
import { usePersistentSet } from '../hooks/use-persistent-set.js';
import { createPersistentSet } from '../stores/ui-state-store.js';

const expandedLogStore = createPersistentSet('logs.expanded');
const fieldsOpenLogStore = createPersistentSet('logs.fields');

const t = (key, vars) => {
    try {
        if (window.I18N && typeof window.I18N.t === 'function') {
            return window.I18N.t(key, vars);
        }
    } catch (e) { /* keep the key */ }
    return key;
};

const fieldPairs = (fields) => {
    if (!fields || typeof fields !== 'object') return [];
    return Object.keys(fields).sort().map((k) => {
        const v = fields[k];
        const text = (v === null || v === undefined) ? ''
            : (typeof v === 'object' ? JSON.stringify(v) : String(v));
        return [k, text];
    });
};

const fieldsSearchText = (fields) => fieldPairs(fields)
    .map((p) => p[0] + '=' + p[1])
    .join(' ');

const logKeyBase = (log) => JSON.stringify([
    log.time || '',
    log.level || '',
    log.source || '',
    log.message || '',
    fieldPairs(log.fields),
]);

// 32-bit FNV-1a: стабильный ключ по содержимому записи. Полный JSON в key/DOM
// повторял бы длинные сообщения и раздувал память; коллизии для 1000 строк
// разводятся occurrence-суффиксом ниже.
function hashString(text) {
    let hash = 2166136261;
    for (let i = 0; i < text.length; i++) {
        hash ^= text.charCodeAt(i);
        hash = Math.imul(hash, 16777619);
    }
    return (hash >>> 0).toString(36);
}

function keyedEntries(entries) {
    const seen = new Map();
    const out = [];
    entries.forEach((log) => {
        if (!log) return;
        const base = hashString(logKeyBase(log));
        const occurrence = seen.get(base) || 0;
        seen.set(base, occurrence + 1);
        out.push({
            log,
            key: base + '#' + occurrence,
        });
    });
    return out;
}

function useStoreEntries(store) {
    const [entries, setEntries] = useState(() => store.getEntries());

    useEffect(() => {
        let alive = true;
        const sync = () => {
            if (alive) setEntries(store.getEntries());
        };
        const unsubscribe = store.subscribe(sync);
        // Подписка могла опоздать к обновлению, пришедшему между render и
        // effect. sync() закрывает это окно.
        sync();
        return () => {
            alive = false;
            unsubscribe();
        };
    }, [store]);

    return entries;
}

function LogEntry({ log, logKey, expanded, fieldsOpen, onToggleExpanded, onToggleFields }) {
    const level = String(log.level || 'info').toLowerCase();
    const message = String(log.message || '');
    const pairs = fieldPairs(log.fields);
    const long = message.length > 220 || message.indexOf('\n') !== -1 || pairs.length > 0;

    return (
        <div className={'log-entry log-' + level + (long ? ' log-entry-long' : '')}>
            <span className="log-time">{log.time || ''}</span>
            <span className={'log-level ' + level}>{log.level || 'INFO'}</span>
            {log.source ? <span className="log-source">{String(log.source)}</span> : null}
            <div className="log-body">
                <div
                    className={'log-message' + (expanded ? ' log-message-expanded' : '')}
                    title={message}
                >
                    {message}
                </div>
                {long ? (
                    <button
                        type="button"
                        className="btn-link log-expand-btn"
                        onClick={() => onToggleExpanded(logKey)}
                    >
                        {expanded ? t('logs.collapse') : t('logs.expand')}
                    </button>
                ) : null}
                {pairs.length ? (
                    <details
                        className="log-fields"
                        open={fieldsOpen}
                        onToggle={(event) => onToggleFields(logKey, !!event.currentTarget.open)}
                    >
                        <summary>{t('logs.fields')} ({pairs.length})</summary>
                        <div className="log-fields-grid">
                            {pairs.flatMap((pair) => [
                                <div className="log-field-key" key={'k:' + pair[0]}>{pair[0]}</div>,
                                <div className="log-field-val" key={'v:' + pair[0]}>{pair[1]}</div>,
                            ])}
                        </div>
                    </details>
                ) : null}
            </div>
        </div>
    );
}

export default function LogsList({ store }) {
    const entries = useStoreEntries(store);
    const [langRevision, setLangRevision] = useState(0);
    const expandedKeys = usePersistentSet(expandedLogStore);
    const fieldsOpenKeys = usePersistentSet(fieldsOpenLogStore);

    useEffect(() => {
        const onLanguage = () => setLangRevision((value) => value + 1);
        window.addEventListener('i18n:changed', onLanguage);
        return () => window.removeEventListener('i18n:changed', onLanguage);
    }, []);

    const toggleExpanded = (key) => expandedLogStore.toggle(key);
    const setFieldsOpen = (key, open) => {
        if (open) fieldsOpenLogStore.add(key); else fieldsOpenLogStore.remove(key);
    };

    const filters = window.logFilters || {};
    const levelFilter = filters.level || 'all';
    const search = String(filters.search || '').trim().toLowerCase();

    const keyed = useMemo(() => keyedEntries(entries), [entries]);
    const filtered = useMemo(() => {
        return keyed.filter(({ log }) => {
            if (levelFilter !== 'all' && String(log.level || '').toLowerCase() !== levelFilter) {
                return false;
            }
            if (!search) return true;
            const haystack = [
                log.message || '',
                log.source || '',
                fieldsSearchText(log.fields),
            ].join(' ').toLowerCase();
            return haystack.indexOf(search) !== -1;
        });
    }, [keyed, levelFilter, search]);

    // #logsCount находится в legacy-заголовке карточки, вне острова.
    useEffect(() => {
        const countEl = document.getElementById('logsCount');
        if (!countEl) return;
        countEl.textContent = entries.length
            ? t('logs.count', { shown: filtered.length, total: entries.length })
            : '';
    }, [entries.length, filtered.length, langRevision]);

    return (
        <div className="logs-list">
            {filtered.length
                ? filtered.slice(0, 1000).map((entry) => (
                    <LogEntry
                        key={entry.key}
                        log={entry.log}
                        logKey={entry.key}
                        expanded={expandedKeys.has(entry.key)}
                        fieldsOpen={fieldsOpenKeys.has(entry.key)}
                        onToggleExpanded={toggleExpanded}
                        onToggleFields={setFieldsOpen}
                    />
                ))
                : <div className="logs-empty">{t('logs.no_logs')}</div>}
        </div>
    );
}
