/**
 * R909 models grid — keyed-карточки моделей.
 *
 * Каркас страницы, поиск, сортировка и bulk-тулбар остаются legacy. Legacy
 * modelsPage() собирает модели/backendMap и кладёт снимок в models-store;
 * Preact владеет ключевыми карточками и после каждого commit заново применяет
 * текущие сортировку/поиск/тулбар (они DOM-ориентированные и уже проверены).
 * Карточки с одинаковым backend+model не пересоздаются при опросе, а состояние
 * выбора/раскрытия не теряется.
 */
import { Fragment } from 'preact';
import { useEffect, useLayoutEffect, useState } from 'preact/hooks';

const t = (key, vars) => {
    try {
        if (window.I18N && typeof window.I18N.t === 'function') {
            return window.I18N.t(key, vars);
        }
    } catch (e) { /* keep the key */ }
    return key;
};

function useStoreModels(store) {
    const [payload, setPayload] = useState(() => store.getModels());

    useEffect(() => {
        let alive = true;
        const sync = () => {
            if (alive) setPayload(store.getModels());
        };
        const unsubscribe = store.subscribe(sync);
        sync();
        return () => {
            alive = false;
            unsubscribe();
        };
    }, [store]);

    return payload;
}

export default function ModelsGrid({ store }) {
    const payload = useStoreModels(store);
    const [langRevision, setLangRevision] = useState(0);

    useEffect(() => {
        const onLanguage = () => setLangRevision((value) => value + 1);
        window.addEventListener('i18n:changed', onLanguage);
        return () => window.removeEventListener('i18n:changed', onLanguage);
    }, []);

    // Сортировка/поиск/тулбар живут в legacy-хелперах и работают с DOM. После
    // каждого commit заново применяем их: иначе новый опрос вернул бы карточки
    // в порядке store и снял/потерял видимость и bulk-выбор.
    useLayoutEffect(() => {
        // Пустой снимок (загрузка/переход) не должен вызывать renderToolbar:
        // его syncSelectionWithDom увидел бы отсутствие карточек и стёр бы
        // восстановленный из sessionStorage выбор до прихода моделей.
        if (!payload || !Array.isArray(payload.models) || !payload.models.length) return;
        try {
            if (window.ui && typeof window.ui.applyModelsSort === 'function') {
                window.ui.applyModelsSort();
            }
        } catch (e) { /* ignore */ }
        try {
            if (window.ui && typeof window.ui.filterModels === 'function') {
                const input = document.getElementById('modelsSearch');
                window.ui.filterModels(input ? input.value : '');
            }
        } catch (e) { /* ignore */ }
        try {
            if (window.bulkModels && typeof window.bulkModels.renderToolbar === 'function') {
                window.bulkModels.renderToolbar();
            }
        } catch (e) { /* ignore */ }
    }, [payload, langRevision]);

    const models = payload && Array.isArray(payload.models) ? payload.models : [];
    const backendMap = payload && payload.backendMap && typeof payload.backendMap === 'object'
        ? payload.backendMap
        : {};

    if (!models.length) {
        return <div className="loading">{t('models.no_models')}</div>;
    }

    const buildCard = window.Renderers && typeof window.Renderers.modelCardData === 'function'
        ? window.Renderers.modelCardData
        : null;
    if (!buildCard) {
        return <div className="loading">{t('common.error')}</div>;
    }

    const backendList = Object.keys(backendMap).map(function (key) { return backendMap[key]; });
    const keyOf = window.Renderers && typeof window.Renderers.modelCardKey === 'function'
        ? window.Renderers.modelCardKey
        : function (backend, name) { return String(backend || '') + '\u0000' + String(name || ''); };

    return (
        <Fragment>
            {models.map((model) => {
                const card = buildCard(model, backendMap, backendList);
                const key = keyOf(card.backend, card.model);
                return (
                    <div
                        key={key}
                        className={card.className}
                        data-backend={card.backend}
                        data-model={card.model}
                        data-model-name={card.modelNameLower}
                        data-backend-type={card.backendType}
                        data-size-bytes={card.sizeBytes}
                        data-vram-mb={card.vramMb}
                        dangerouslySetInnerHTML={{ __html: card.inner }}
                    />
                );
            })}
        </Fragment>
    );
}
