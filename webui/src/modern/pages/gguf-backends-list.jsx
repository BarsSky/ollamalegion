/**
 * R909 stage 3 — keyed-список бэкендов GGUF.
 *
 * Разметка одной карточки остаётся в legacy `GgufModule.renderBackendItemParts`
 * (тот же HTML-контракт, что и в fallback), а Preact владеет узлами: key =
 * backend.id, поэтому обновление метрик/loader-строк не пересоздаёт DOM
 * соседних карточек и не сбрасывает выбранный backend. Клик по карточке
 * обрабатывается делегированным listener'ом на #ggufBackendList (bindEvents).
 */
import { Fragment } from 'preact';
import { useEffect, useMemo, useState } from 'preact/hooks';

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

function emptyState(M, key, fallback) {
    let text = fallback;
    try {
        if (M && typeof M._ === 'function') text = M._(key, fallback);
    } catch (e) { /* keep fallback */ }
    return <div className="gguf-empty-state">{text}</div>;
}

export default function GgufBackendsList({ store }) {
    const backends = useStoreBackends(store);
    const [langRevision, setLangRevision] = useState(0);

    useEffect(() => {
        const onLanguage = () => setLangRevision((value) => value + 1);
        window.addEventListener('i18n:changed', onLanguage);
        return () => window.removeEventListener('i18n:changed', onLanguage);
    }, []);

    const content = useMemo(() => {
        const M = (typeof window !== 'undefined' && window.GgufModule) || {};
        const state = (M && M.state) || {};
        if (!state.backendDataLoaded) {
            return emptyState(M, 'gguf.loading_backends', 'Загрузка бэкендов…');
        }
        if (!Array.isArray(backends) || !backends.length) {
            return emptyState(M, 'gguf.no_registered_backends', 'Нет зарегистрированных бэкендов');
        }
        if (typeof M.renderBackendItemParts !== 'function') {
            return emptyState(M, 'common.error', 'Ошибка');
        }
        return backends.map(function (backend, index) {
            const parts = M.renderBackendItemParts(backend);
            const id = String((parts && parts.id) || (backend && backend.id) || ('__index_' + index));
            return (
                <div
                    key={id}
                    className={parts.className || 'gguf-backend-item'}
                    data-backend-id={id}
                    dangerouslySetInnerHTML={{ __html: parts.innerHtml || '' }}
                />
            );
        });
    }, [backends, langRevision]);

    return <Fragment>{content}</Fragment>;
}
