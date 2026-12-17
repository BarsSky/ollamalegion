/**
 * R909 pilot page: queue rendered by Preact + TanStack Query.
 *
 * Why this page first: it is the clearest example of the old failure mode —
 * fetchQueue(), fetchQueueDetails() and fetchQueueHistory() each called
 * refreshPage('queue'), so one 5s tick could rebuild the table more than once.
 * Here the page has one QueryClient subscription, stable row keys and no
 * page-wide innerHTML replacement.
 */
import { useEffect, useMemo } from 'preact/hooks';
import { useQuery } from '@tanstack/preact-query';
import {
    markQueryError,
    markQueryFresh,
    pageQueryEnabled,
    refreshIntervalFor,
    usePageQuery,
} from '../runtime.js';

const t = (key, vars) => {
    try {
        if (window.I18N && typeof window.I18N.t === 'function') {
            return window.I18N.t(key, vars);
        }
    } catch (e) { /* keep the key as a last-resort label */ }
    return key;
};

const num = (value, fallback) => {
    const n = Number(value);
    return Number.isFinite(n) ? n : (fallback || 0);
};

const gateLabel = (gate) => {
    const map = {
        disk: 'queue.gate.disk',
        ram: 'queue.gate.ram',
        vram: 'queue.gate.vram',
        window: 'queue.gate.window',
        slots: 'queue.gate.slots',
    };
    return t(map[gate] || String(gate || '-'));
};

const gateNotices = (queue) => {
    const notices = queue && queue.gates && Array.isArray(queue.gates.notices)
        ? queue.gates.notices : [];
    return notices.filter((n) => n && typeof n === 'object' && n.gate);
};

const gateReasonFor = (notices, backendID) => {
    if (!notices || !backendID) return null;
    return notices.find((n) => n && n.backend_id === backendID) || null;
};

const protocolBadge = (protocol) => {
    try {
        if (window.Renderers && typeof window.Renderers.protocolBadge === 'function') {
            return window.Renderers.protocolBadge(protocol || '');
        }
    } catch (e) { /* optional decorative badge */ }
    return '';
};

const emptyRow = (colSpan, message) => (
    <tr>
        <td colSpan={colSpan} className="empty-cell">{message}</td>
    </tr>
);

function MetricCard({ label, value }) {
    return (
        <div className="metric-card">
            <div className="metric-header">
                <span className="metric-label">{label}</span>
            </div>
            <div className="metric-value">{value}</div>
        </div>
    );
}

function QueueVisualization({ view }) {
    if (view.mode !== 'admission') {
        const max = Math.max(1, view.legacyMax || 0);
        const pct = Math.max(0, Math.min(100, Math.round((num(view.waiting) / max) * 100)));
        return (
            <div className="queue-visualization">
                <div className="queue-bar">
                    <div className="queue-fill" style={{ width: pct + '%' }} />
                </div>
                <div className="queue-labels">
                    <span>0</span>
                    <span>{Math.round(max / 2)}</span>
                    <span>{view.legacyMax}</span>
                </div>
            </div>
        );
    }

    const footnote = (
        <div className="queue-adm-note">
            {t('queue.admission_note', {
                served: view.processed,
                timeouts: view.timeouts,
                seconds: view.waitMaxSec,
            })}
        </div>
    );

    if (!view.byBackend || !view.byBackend.length) {
        return (
            <div className="queue-visualization">
                <div className="queue-adm-empty">{t('queue.admission_idle')}</div>
                {footnote}
            </div>
        );
    }

    const maxCount = view.byBackend.reduce((max, item) => Math.max(max, item.count || 0), 1);
    return (
        <div className="queue-visualization">
            <div className="queue-adm-list">
                {view.byBackend.map((item) => (
                    <div className="queue-adm-row" key={'backend:' + item.backend}>
                        <span className="queue-adm-name">{item.backend}</span>
                        <span className="queue-adm-bar">
                            <span
                                className="queue-fill"
                                style={{ width: Math.round((item.count / maxCount) * 100) + '%' }}
                            />
                        </span>
                        <span className="queue-adm-count">{item.count}</span>
                    </div>
                ))}
            </div>
            {footnote}
        </div>
    );
}

function Gates({ notices }) {
    if (!notices.length) return null;
    return (
        <div className="card">
            <div className="card-header">
                <h3>
                    <i className="fas fa-circle-exclamation section-icon-i" />
                    {' '}
                    <span>{t('queue.gates_title')}</span>
                </h3>
                <span className="badge badge-info">{notices.length}</span>
            </div>
            <p className="form-hint">{t('queue.gates_hint')}</p>
            <div className="table-responsive">
                <table className="data-table">
                    <thead>
                        <tr>
                            <th>{t('queue.gates_col_gate')}</th>
                            <th>{t('sessions.backend')}</th>
                            <th>{t('queue.gates_col_reason')}</th>
                        </tr>
                    </thead>
                    <tbody>
                        {notices.map((notice, index) => (
                            <tr key={'gate:' + (notice.backend_id || '-') + ':' + notice.gate + ':' + index}>
                                <td><span className="badge badge-warning">{gateLabel(notice.gate)}</span></td>
                                <td>{notice.backend_id || '-'}</td>
                                <td>
                                    {notice.message || ''}
                                    {notice.count > 1 ? <span className="queue-gate-count"> ×{notice.count}</span> : null}
                                </td>
                            </tr>
                        ))}
                    </tbody>
                </table>
            </div>
        </div>
    );
}

function AdmissionRows({ view, notices }) {
    if (!view.detail.length) return emptyRow(5, t('queue.no_tasks'));
    return view.detail.map((w, index) => {
        const position = w.position && w.position > 0 ? w.position : index + 1;
        const reason = gateReasonFor(notices, w.backend);
        const sessionLabel = w.sessionKnown
            ? (w.session || '-')
            : t('queue.session_unidentified');
        const waited = (num(w.waitedMs) / 1000).toFixed(1) + t('renderers.seconds');
        return (
            <tr key={'waiting:' + (w.session || '-') + ':' + (w.backend || '-') + ':' + position}>
                <td>{position}</td>
                <td>
                    <code title={w.session || ''}>{sessionLabel}</code>
                    <span dangerouslySetInnerHTML={{ __html: protocolBadge(w.protocol) }} />
                </td>
                <td>{w.backend || '-'}</td>
                <td>{waited}</td>
                <td>
                    <span className="queue-task-status pending">{t('queue.admission_status')}</span>
                    {reason ? (
                        <div className="queue-task-reason">
                            {gateLabel(reason.gate)}: {reason.message || ''}
                        </div>
                    ) : null}
                </td>
            </tr>
        );
    });
}

function LegacyRows({ tasks, notices }) {
    if (!tasks.length) return emptyRow(5, t('queue.no_tasks'));
    return tasks.map((task, index) => {
        const status = task.status || 'pending';
        const statusClass = status === 'processing' ? 'processing' : (status === 'completed' ? 'completed' : 'pending');
        const statusText = status === 'processing' ? t('queue.processing')
            : (status === 'completed' ? t('queue.completed') : t('queue.pending'));
        const waitMs = num(task.waitTimeMs);
        const waitTime = waitMs > 0 ? (waitMs / 1000).toFixed(1) + t('renderers.seconds') : '-';
        const reason = gateReasonFor(notices, task.target);
        return (
            <tr key={'task:' + (task.model || '-') + ':' + (task.target || '-') + ':' + (task.enqueued || '') + ':' + index}>
                <td>{index + 1}</td>
                <td><code>{task.model || '-'}</code></td>
                <td>{task.target || 'Auto'}</td>
                <td>{waitTime}</td>
                <td>
                    <span className={'queue-task-status ' + statusClass}>{statusText}</span>
                    {reason ? (
                        <div className="queue-task-reason">
                            {gateLabel(reason.gate)}: {reason.message || ''}
                        </div>
                    ) : null}
                </td>
            </tr>
        );
    });
}

export default function QueuePage() {
    const runtime = usePageQuery('queue');
    const interval = refreshIntervalFor(runtime);
    const statsQuery = useQuery({
        queryKey: ['queue', 'stats'],
        queryFn: () => window.Api.queueStats(),
        enabled: pageQueryEnabled(runtime),
        refetchInterval: interval,
        refetchIntervalInBackground: false,
        retry: 1,
    });

    const stats = statsQuery.data;
    const view = useMemo(() => {
        try {
            if (window.Renderers && typeof window.Renderers.queueView === 'function') {
                return window.Renderers.queueView(stats || {});
            }
        } catch (e) { /* fall through to shape below */ }
        return {
            mode: 'legacy', waiting: 0, processed: 0, avgWaitMs: 0, activeSessions: 0,
            workers: 0, waitMaxSec: 0, timeouts: 0, legacyMax: 0, byBackend: [], detail: [],
        };
    }, [stats]);
    const notices = useMemo(() => gateNotices(stats), [stats]);
    const admission = view.mode === 'admission';

    const detailsQuery = useQuery({
        queryKey: ['queue', 'details'],
        queryFn: () => window.Api.queueDetails(),
        enabled: pageQueryEnabled(runtime) && !!stats && !admission,
        refetchInterval: interval,
        refetchIntervalInBackground: false,
        retry: 1,
    });
    const legacyTasks = detailsQuery.data && Array.isArray(detailsQuery.data.all)
        ? detailsQuery.data.all : [];

    useEffect(() => {
        markQueryFresh(statsQuery.dataUpdatedAt);
    }, [statsQuery.dataUpdatedAt]);
    useEffect(() => {
        markQueryError(statsQuery.error);
    }, [statsQuery.error]);

    if (statsQuery.error && !stats) {
        return (
            <div className="alert alert-error">
                {t('common.error')}: {String(statsQuery.error.message || statsQuery.error)}
            </div>
        );
    }

    const loading = !stats && statsQuery.isPending;
    const dash = (value) => (loading ? '-' : value);
    const labels = admission
        ? {
            position: 'queue.admission_waiting',
            max: 'queue.admission_wait_max',
            processed: 'queue.admission_served',
            workers: 'queue.admission_active',
            avgWait: 'queue.estimated_wait',
        }
        : {
            position: 'queue.position',
            max: 'queue.max_size',
            processed: 'queue.completed',
            workers: 'queue.workers',
            avgWait: 'queue.estimated_wait',
        };

    return (
        <div className="queue-modern">
            <div className="metrics-grid">
                <MetricCard label={t(labels.position)} value={dash(view.waiting)} />
                <MetricCard label={t(labels.max)} value={dash(admission ? view.waitMaxSec : view.legacyMax)} />
                <MetricCard label={t(labels.processed)} value={dash(view.processed)} />
                <MetricCard label={t(labels.workers)} value={dash(admission ? view.activeSessions : view.workers)} />
                <MetricCard
                    label={t(labels.avgWait)}
                    value={dash(view.avgWaitMs > 0 ? (view.avgWaitMs / 1000).toFixed(1) + t('renderers.seconds') : '-')}
                />
                <MetricCard label={t('queue.timeouts')} value={dash(view.timeouts)} />
            </div>

            {statsQuery.error && stats ? (
                <div className="alert alert-warning">
                    {t('common.error')}: {String(statsQuery.error.message || statsQuery.error)}
                </div>
            ) : null}

            <div className="card">
                <div className="card-header">
                    <h3>
                        <i className="fas fa-layer-group section-icon-i" />
                        {' '}
                        <span>{t('queue.visualization')}</span>
                    </h3>
                </div>
                <QueueVisualization view={view} />
            </div>

            <Gates notices={notices} />

            <div className="card">
                <div className="card-header">
                    <h3>
                        <i className="fas fa-list-ol section-icon-i" />
                        {' '}
                        <span>{t('queue.title')}</span>
                    </h3>
                    <span className="badge badge-info">
                        {loading ? '-' : (admission ? view.detail.length : legacyTasks.length)}
                    </span>
                </div>
                <div className="table-responsive">
                    <table className="data-table" data-queue-tasks>
                        <thead>
                            <tr>
                                <th>#</th>
                                <th>{admission ? t('queue.col_client') : t('sessions.model')}</th>
                                <th>{t('sessions.backend')}</th>
                                <th>{t('queue.waiting_since')}</th>
                                <th>{t('queue.status')}</th>
                            </tr>
                        </thead>
                        <tbody>
                            {loading
                                ? emptyRow(5, t('common.loading'))
                                : (admission
                                    ? <AdmissionRows view={view} notices={notices} />
                                    : <LegacyRows tasks={legacyTasks} notices={notices} />)}
                        </tbody>
                    </table>
                </div>
            </div>
        </div>
    );
}
