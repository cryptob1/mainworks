import { useEffect, useRef, useState } from 'react';

/** The Map's own size as the viewer dragged it: the scene's height and the side card's width, kept in this browser. Null is the page's default. */
export interface MapSize { height: number | null; panel: number | null }

export const MAP_SIZE_KEY = 'mainworks.map.size';
export const HEIGHT_RANGE = { min: 320, max: 1600 } as const;
export const PANEL_RANGE = { min: 260, max: 640 } as const;
export const DEFAULT_PANEL = 340;

const clamp = (range: { min: number; max: number }, value: number) => Math.round(Math.min(range.max, Math.max(range.min, value)));

/** A size inside the bounds: the height between 320 and 1600 px, the card between 260 and 640 px and never past 60% of the stage. */
export function clampSize(size: MapSize, stageWidth = Infinity): MapSize {
  return {
    height: size.height === null ? null : clamp(HEIGHT_RANGE, size.height),
    panel: size.panel === null ? null : clamp({ min: PANEL_RANGE.min, max: Math.max(PANEL_RANGE.min, Math.min(PANEL_RANGE.max, stageWidth * 0.6)) }, size.panel),
  };
}

export function readSize(store: Pick<Storage, 'getItem'> | null = typeof localStorage === 'undefined' ? null : localStorage): MapSize {
  try {
    const saved = JSON.parse(store?.getItem(MAP_SIZE_KEY) ?? 'null');
    return clampSize({ height: typeof saved?.height === 'number' ? saved.height : null, panel: typeof saved?.panel === 'number' ? saved.panel : null });
  } catch { return { height: null, panel: null }; }
}

/** The size, a setter that holds to the bounds and keeps it, and one that applies at most once an animation frame while a handle is dragged. */
export function useMapSize(): { size: MapSize; set(next: MapSize): void; drag(next: MapSize): void } {
  const [size, setSize] = useState<MapSize>(() => readSize());
  const frame = useRef(0), pending = useRef<MapSize | null>(null);
  useEffect(() => () => cancelAnimationFrame(frame.current), []);
  const set = (next: MapSize) => {
    const kept = clampSize(next, typeof window === 'undefined' ? Infinity : window.innerWidth);
    setSize(kept);
    try { localStorage.setItem(MAP_SIZE_KEY, JSON.stringify(kept)); } catch { /* it lasts this visit */ }
  };
  const drag = (next: MapSize) => {
    pending.current = next;
    if (frame.current) return;
    frame.current = requestAnimationFrame(() => { frame.current = 0; if (pending.current) set(pending.current); });
  };
  return { size, set, drag };
}
