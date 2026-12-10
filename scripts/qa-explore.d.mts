import type { BrowserContext, Page } from '@playwright/test';

export interface QaWalkDefect { route: string; symptom: string; detail: string; screenshot: string }
export const loadingLine: RegExp;
export function settle(tab: Page, timeout?: number, passes?: number): Promise<void>;
export function readOnly(target: Page | BrowserContext, refused: string[]): Promise<void>;
export function addDefect(defects: QaWalkDefect[], route: string, symptom: string, detail: string, screenshot: string): void;
export function explorePage(tab: Page, options: { url: string; page: string; width: number; name: string; defects: QaWalkDefect[]; refused: string[] }): Promise<void>;
