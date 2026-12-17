/**
 * R909 usePersistentSet — подписка Preact-компонента на persistent UI-set.
 */
import { useEffect, useState } from 'preact/hooks';

export function usePersistentSet(store) {
    const [values, setValues] = useState(() => store.values());

    useEffect(() => {
        let alive = true;
        const sync = () => {
            if (alive) setValues(store.values());
        };
        const unsubscribe = store.subscribe(sync);
        sync();
        return () => {
            alive = false;
            unsubscribe();
        };
    }, [store]);

    return values;
}
