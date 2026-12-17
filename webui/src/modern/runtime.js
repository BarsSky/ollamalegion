/**
 * R909 WebUI modern runtime — shared query/client state for the Preact pages.
 *
 * This module is bundled by scripts/build-webui-modern.js. It deliberately does
 * not own page-specific data; it only provides the shared QueryClient and the
 * event bridge to the legacy application shell.
 */
import { QueryClient, useQueryClient } from '@tanstack/preact-query';
import { useEffect, useRef, useState } from 'preact/hooks';

export const REFRESH_INTERVAL_MS = () => {
    const configured = Number(window.WEBUI_CONFIG && window.WEBUI_CONFIG.REFRESH_INTERVAL);
    return configured > 0 ? configured : 5000;
};

const queryClient = new QueryClient({
    defaultOptions: {
        queries: {
            retry: 1,
            refetchOnWindowFocus: false,
            refetchOnReconnect: true,
            staleTime: 0,
            gcTime: 5 * 60 * 1000,
        },
    },
});

export function getQueryClient() {
    return queryClient;
}

// R909: WebSocket-события backend/metrics меняют состав агентов, очередь и
// привязки сессий. Сервер исторически присылает snake_case (`status_change`),
// а legacy-shell местами ждёт camelCase; normalizer принимает оба варианта.
const WS_QUERY_INVALIDATION = {
    backendAdd: ['agents', 'queue', 'sessions'],
    backendRemove: ['agents', 'queue', 'sessions'],
    statusChange: ['agents', 'queue', 'sessions'],
    limitsChange: ['agents', 'queue', 'sessions'],
    reconfigureRequest: ['agents', 'queue', 'sessions'],
    autotuneReloadTriggered: ['agents', 'queue', 'sessions'],
    autotuneReloadSucceeded: ['agents', 'queue', 'sessions'],
    autotuneReloadFailed: ['agents', 'queue', 'sessions'],
};

export function normalizeWsEventType(eventType) {
    const raw = String(eventType || '').trim();
    if (!raw) return '';
    if (/[_-]/.test(raw)) {
        return raw.replace(/[_-]([a-z])/g, function (_, letter) { return letter.toUpperCase(); });
    }
    return raw.charAt(0).toLowerCase() + raw.slice(1);
}

export function queryKeysForEvent(eventType) {
    const keys = WS_QUERY_INVALIDATION[normalizeWsEventType(eventType)];
    return keys ? keys.slice() : [];
}

export function currentPage() {
    try {
        // app.js publishes the live page on App.state; window.ui deliberately
        // does not expose switchPage/getCurrentPage (R680). Prefer the published
        // state, with the optional ui getter as a compatibility fallback.
        if (window.App && window.App.state && window.App.state.currentPage) {
            return String(window.App.state.currentPage || '');
        }
        if (window.ui && typeof window.ui.getCurrentPage === 'function') {
            return String(window.ui.getCurrentPage() || '');
        }
    } catch (e) { /* legacy shell may not be ready */ }
    return '';
}

export function autoRefreshEnabled() {
    try {
        if (window.DataRefresh && typeof window.DataRefresh.isAuto === 'function') {
            return window.DataRefresh.isAuto() !== false;
        }
    } catch (e) { /* treat as enabled until DataRefresh is ready */ }
    return true;
}

export function authExpiredNow() {
    try {
        if (window.DataRefresh) {
            if (typeof window.DataRefresh.isAuthExpired === 'function') {
                return window.DataRefresh.isAuthExpired() === true;
            }
            if (window.DataRefresh._state) {
                return window.DataRefresh._state.authExpired === true;
            }
        }
    } catch (e) { /* treat as active until DataRefresh is ready */ }
    return false;
}

/**
 * usePageRuntime — subscribe to the few global events that affect a page's
 * data cadence. Server data itself is owned by TanStack Query; this hook only
 * tracks "is this page visible?", "is auto-refresh enabled?" and "is the
 * session expired?".
 *
 * The returned `revision` is incremented on language changes so components
 * using I18N.t re-render immediately when the operator switches language.
 */
export function usePageRuntime(page) {
    const [runtime, setRuntime] = useState(function () {
        return {
            active: currentPage() === page,
            auto: autoRefreshEnabled(),
            authExpired: authExpiredNow(),
            revision: 0,
        };
    });

    useEffect(function () {
        function sync() {
            setRuntime(function (prev) {
                return {
                    active: currentPage() === page,
                    auto: autoRefreshEnabled(),
                    authExpired: authExpiredNow(),
                    revision: prev.revision + 1,
                };
            });
        }
        function onPage(ev) {
            const next = ev && ev.detail ? ev.detail.page : currentPage();
            setRuntime(function (prev) {
                return {
                    active: String(next || '') === page,
                    auto: autoRefreshEnabled(),
                    authExpired: authExpiredNow(),
                    revision: prev.revision + 1,
                };
            });
        }
        window.addEventListener('ollama:page-change', onPage);
        window.addEventListener('ollama:app-ready', sync);
        window.addEventListener('ollama:auto-change', sync);
        window.addEventListener('ollama:auth-change', sync);
        window.addEventListener('i18n:changed', sync);
        sync();
        return function () {
            window.removeEventListener('ollama:page-change', onPage);
            window.removeEventListener('ollama:app-ready', sync);
            window.removeEventListener('ollama:auto-change', sync);
            window.removeEventListener('ollama:auth-change', sync);
            window.removeEventListener('i18n:changed', sync);
        };
    }, [page]);

    return runtime;
}

/**
 * usePageQuery — tiny wrapper that keeps the legacy Refresh button, the
 * visibility/auto-refresh policy and TanStack Query in one place. Page
 * components still call useQuery for their own keys.
 */
export function usePageQuery(page) {
    const runtime = usePageRuntime(page);
    const client = useQueryClient();
    const previous = useRef({
        active: runtime.active,
        auto: runtime.auto,
        authExpired: runtime.authExpired,
    });

    // Entering a page (or resuming auto-refresh / a valid session) invalidates
    // its cached slices once, so returning to it never shows a stale snapshot
    // while the next interval is pending. The initial mount is excluded: the
    // page's own useQuery already starts the first fetch, and invalidating here
    // would duplicate it on every page load.
    useEffect(function () {
        const was = previous.current;
        previous.current = {
            active: runtime.active,
            auto: runtime.auto,
            authExpired: runtime.authExpired,
        };
        const nowPolling = runtime.active && runtime.auto && !runtime.authExpired;
        const wasPolling = was.active && was.auto && !was.authExpired;
        if (nowPolling && !wasPolling) {
            client.invalidateQueries({ queryKey: [page], refetchType: 'active' });
        }
    }, [runtime.active, runtime.auto, runtime.authExpired, page, client]);

    return runtime;
}

export function pageQueryEnabled(runtime) {
    return !!runtime.active && !runtime.authExpired;
}

export function refreshIntervalFor(runtime) {
    return runtime.active && runtime.auto && !runtime.authExpired
        ? REFRESH_INTERVAL_MS()
        : false;
}

export function markQueryFresh(dataUpdatedAt) {
    if (dataUpdatedAt && window.DataRefresh && typeof window.DataRefresh.markFresh === 'function') {
        window.DataRefresh.markFresh();
    }
}

export function markQueryError(error) {
    if (error && window.DataRefresh && typeof window.DataRefresh.markError === 'function') {
        window.DataRefresh.markError(error);
    }
}
