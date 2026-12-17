/**
 * R909 backends rows — keyed-таблица бэкендов.
 *
 * Содержимое ячеек строит проверенная legacy-функция Renderers.backendsRow
 * (тот же HTML-контракт, что и раньше). Preact владеет только строками:
 * стабильный key = backend.id, раскрытые ID живут в UI-состоянии компонента.
 * Поэтому опрос не пересоздаёт <tr>, не перерисовывает страницу целиком и не
 * закрывает раскрытые детали. Inline-обработчики действий (ui.editBackend и
 * т. д.) остаются рабочими; stopPropagation в них не даёт клику по кнопке
 * переключить строку.
 */
import { Fragment } from 'preact';
import { useEffect, useMemo, useState } from 'preact/hooks';
import { usePersistentSet } from '../hooks/use-persistent-set.js';
import { createPersistentSet } from '../stores/ui-state-store.js';

const expandedBackendsStore = createPersistentSet('backends.expanded');

const t = (key, vars) => {
    try {
        if (window.I18N && typeof window.I18N.t === 'function') {
            return window.I18N.t(key, vars);
        }
    } catch (e) { /* keep the key */ }
    return key;
};

function useStoreBackends(store) {
    const [backends, setBackends] = useState(() => store.getBackends());

    useEffect(() => {
        let alive = true;
        const sync = () => {
            if (alive) setBackends(store.getBackends());
        };
        const unsubscribe = store.subscribe(sync);
        sync();
        return () => {
            alive = false;
            unsubscribe();
        };
    }, [store]);

    return backends;
}

function emptyRow(text) {
    return (
        <tr>
            <td colSpan="14" className="loading-cell">{text}</td>
        </tr>
    );
}

export default function BackendsRows({ store }) {
    const backends = useStoreBackends(store);
    const [langRevision, setLangRevision] = useState(0);
    const expandedIds = usePersistentSet(expandedBackendsStore);

    useEffect(() => {
        const onLanguage = () => setLangRevision((value) => value + 1);
        window.addEventListener('i18n:changed', onLanguage);
        return () => window.removeEventListener('i18n:changed', onLanguage);
    }, []);

    const toggleExpanded = (id) => expandedBackendsStore.toggle(id);

    const rows = useMemo(() => {
        if (!Array.isArray(backends) || !backends.length) {
            return emptyRow(t('renderers.no_data'));
        }
        const buildRow = window.Renderers && typeof window.Renderers.backendsRow === 'function'
            ? window.Renderers.backendsRow
            : null;
        if (!buildRow) {
            return emptyRow(t('common.error'));
        }

        const out = [];
        backends.forEach((b, index) => {
            const id = String((b && b.id) || ('__index_' + index));
            const expanded = expandedIds.has(id);
            const parts = buildRow(b, backends, expanded);
            out.push(
                <tr
                    key={id + ':main'}
                    className="be-main-row"
                    data-backend-id={id}
                    style={{ cursor: 'pointer' }}
                    onClick={() => toggleExpanded(id)}
                    dangerouslySetInnerHTML={{ __html: parts.mainInner }}
                />
            );
            out.push(
                <tr
                    key={id + ':detail'}
                    className="be-detail-row"
                    data-backend-id={id}
                    style={{ display: expanded ? 'table-row' : 'none' }}
                    dangerouslySetInnerHTML={{ __html: parts.detailInner }}
                />
            );
        });
        return out;
    }, [backends, expandedIds, langRevision]);

    return <Fragment>{rows}</Fragment>;
}
