import { useState } from 'react';

/** The Map's overlays a viewer can minimise, each remembered in this browser under its own key. */
export const COLLAPSE_KEYS = { brief: 'mainworks.map.brief-collapsed', panel: 'mainworks.map.panel-collapsed' } as const;

type Store = Pick<Storage, 'getItem' | 'setItem'>;
const local = (): Store | null => { try { return typeof localStorage === 'undefined' ? null : localStorage; } catch { return null; } };

/** Whether the overlay under `key` was left minimised; `fallback` until the viewer chose. */
export function readCollapsed(key: string, fallback: boolean, store: Store | null = local()): boolean {
  const value = store?.getItem(key);
  return value === '1' ? true : value === '0' ? false : fallback;
}

export function writeCollapsed(key: string, collapsed: boolean, store: Store | null = local()): void {
  try { store?.setItem(key, collapsed ? '1' : '0'); } catch { /* private mode: it lasts this visit */ }
}

/** A minimised flag kept in this browser: `[collapsed, set]`. */
export function useCollapsed(key: string, fallback = false): [boolean, (next: boolean) => void] {
  const [collapsed, setCollapsed] = useState(() => readCollapsed(key, fallback));
  return [collapsed, next => { setCollapsed(next); writeCollapsed(key, next); }];
}
