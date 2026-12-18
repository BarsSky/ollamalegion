/**
 * R909 stage 3 — keyed-карточки per-model профилей.
 *
 * CppWorkerParams по-прежнему собирает разметку карточки (renderProfileItem) и
 * обрабатывает действия делегированным кликом. Остров держит карточки по key =
 * имя модели, поэтому обновление одного профиля не пересоздаёт остальные.
 */
import { Fragment } from 'preact';
import { useEffect, useState } from 'preact/hooks';

function useModels(store) {
    const [models, setModels] = useState(() => store.getModels());
    useEffect(() => {
        let alive = true;
        const sync = () => { if (alive) setModels(store.getModels()); };
        const unsubscribe = store.subscribe(sync);
        sync();
        return () => {
            alive = false;
            unsubscribe();
        };
    }, [store]);
    return models;
}

export default function CppProfilesList({ store }) {
    const models = useModels(store);
    const SR = (typeof window !== 'undefined' && window.CppWorkerParams) || null;
    if (!SR || typeof SR.renderProfileItem !== 'function') return null;
    const keys = Object.keys(models || {}).sort();
    if (!keys.length) {
        const html = typeof SR.renderProfilesEmptyHtml === 'function' ? SR.renderProfilesEmptyHtml() : '';
        return <div key="empty" dangerouslySetInnerHTML={{ __html: html }} />;
    }
    return (
        <Fragment>
            {keys.map(function (name) {
                return (
                    <div
                        key={'profile:' + name}
                        data-modern-cpp-profile={name}
                        dangerouslySetInnerHTML={{ __html: SR.renderProfileItem(name, models[name]) }}
                    />
                );
            })}
        </Fragment>
    );
}
