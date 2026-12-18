/**
 * R909 stage 3 — keyed-строки реестра «горячих» настроек.
 *
 * Данные, черновики, сообщения и действия остаются в legacy SettingsRegistry;
 * компонент только владеет DOM. Строка keyed по имени настройки, а поле ввода
 * (input/select) рендерится нативным Preact-элементом: обновление другой строки
 * не пересоздаёт узлы и не сбрасывает фокус/значения. Без ModernUI работает
 * прежний swapPanel.
 */
import { Fragment } from 'preact';
import { useEffect, useState } from 'preact/hooks';

function useRevision(store) {
    const [revision, setRevision] = useState(() => store.getRevision());
    useEffect(() => {
        let alive = true;
        const sync = () => { if (alive) setRevision(store.getRevision()); };
        const unsubscribe = store.subscribe(sync);
        sync();
        return () => {
            alive = false;
            unsubscribe();
        };
    }, [store]);
    return revision;
}

const MONITOR_BUTTON_STYLE = {
    background: 'none',
    border: 0,
    padding: 0,
    color: 'var(--accent,#3b82f6)',
    cursor: 'pointer',
    textDecoration: 'underline',
    fontSize: 'inherit',
};

function HotSettingRow({ item }) {
    const SR = (typeof window !== 'undefined' && window.SettingsRegistry) || null;
    if (!SR || typeof SR.rowView !== 'function') return null;
    const v = SR.rowView(item);
    return (
        <div
            className="hot-setting-row"
            id={'hot-setting-' + v.name}
            data-hot-row={v.name}
            data-hot-source={v.source}
        >
            <div className="hot-setting-head">
                <code className="hot-setting-name">{v.name}</code>
                <span className={v.sourceBadgeClass} data-hot-badge={v.name}>{v.sourceLabel}</span>
                <span
                    className="hot-setting-effective"
                    data-hot-effective={v.name}
                    title={v.effectiveTitle}
                >{v.effectiveText}</span>
            </div>
            <p className="hot-setting-desc">{v.description}</p>
            <div className="hot-setting-controls">
                {v.type === 'bool' ? (
                    <select
                        className="form-control"
                        data-hot-input={v.name}
                        data-admin-only="1"
                        aria-label={v.name}
                        title={v.name}
                        value={v.value}
                    >
                        <option value="0" selected={v.value === '0'}>{v.labels.boolOff}</option>
                        <option value="1" selected={v.value === '1'}>{v.labels.boolOn}</option>
                    </select>
                ) : (
                    <input
                        type="number"
                        step="1"
                        className="form-control"
                        data-hot-input={v.name}
                        data-admin-only="1"
                        aria-label={v.name}
                        title={v.name}
                        value={v.value}
                    />
                )}
                {v.unit ? <span className="hot-setting-unit">{v.unit}</span> : null}
                <button
                    type="button"
                    className="btn btn-primary"
                    data-hot-action="apply"
                    data-hot-name={v.name}
                    data-admin-only="1"
                    disabled={v.busy}
                >{v.labels.apply}</button>
                <button
                    type="button"
                    className="btn btn-secondary"
                    data-hot-action="reset"
                    data-hot-name={v.name}
                    data-hot-admin={v.admin ? '1' : '0'}
                    disabled={!v.canResetNow}
                    title={v.resetTitle}
                >{v.labels.reset}</button>
                {v.message
                    ? <span className={v.message.className}>{v.message.text}</span>
                    : <span className="hot-setting-msg"></span>}
            </div>
            {v.hint ? <p className="hot-setting-hint">{v.hint}</p> : null}
            {v.managed ? (
                <p className="hot-setting-managed" data-hot-managed={v.name}>
                    <i className="fas fa-users-gear" aria-hidden="true"></i>{' '}
                    {v.managedLabel}{' · '}
                    <button type="button" data-open-monitor="1" style={MONITOR_BUTTON_STYLE}>
                        {v.openMonitorLabel}
                    </button>
                </p>
            ) : null}
        </div>
    );
}

export default function HotSettingsPanel({ store }) {
    const revision = useRevision(store);
    const SR = (typeof window !== 'undefined' && window.SettingsRegistry) || null;
    if (!SR || !SR.state) return null;
    const state = SR.state;
    const special = !state.loaded || state.unavailable || state.error ||
        !Array.isArray(state.settings) || state.settings.length === 0;
    if (special) {
        let html = '';
        try { html = typeof SR.renderPanel === 'function' ? SR.renderPanel() : ''; } catch (e) { html = ''; }
        return <div key={'state:' + revision} dangerouslySetInnerHTML={{ __html: html }} />;
    }

    let summary = '';
    try { summary = typeof SR.renderSummaries === 'function' ? SR.renderSummaries() : ''; } catch (e) { summary = ''; }
    let groups = [];
    try { groups = typeof SR.groupItems === 'function' ? SR.groupItems() : []; } catch (e) { groups = []; }

    return (
        <Fragment>
            <div key="summary" dangerouslySetInnerHTML={{ __html: summary }} />
            {groups.map(function (bucket) {
                const group = String(bucket.group || 'other');
                return (
                    <div key={'group:' + group} className="hot-settings-group" data-hot-group={group}>
                        <div dangerouslySetInnerHTML={{ __html: SR.renderGroupHeader(group) }} />
                        {bucket.items.map(function (item) {
                            const name = String(item.name || '');
                            return <HotSettingRow key={'row:' + name} item={item} />;
                        })}
                    </div>
                );
            })}
        </Fragment>
    );
}
