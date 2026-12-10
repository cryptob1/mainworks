/** Evaluated in the page: the loading line it shows, or null. */
export function shownLoadingLine(settled?: false): string | null;
/** Evaluated in the page: true once it has its text and shows no loading line. */
export function shownLoadingLine(settled: true): boolean;
