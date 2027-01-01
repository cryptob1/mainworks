import { after, before } from 'node:test';
import { withDatabase } from './postgres.js';
import { Store } from '../../src/store.js';
import { Engine } from '../../src/engine.js';
import type { Principal } from '../../src/model.js';
import { checkedSubmissions } from './builder-check.js';

export interface TestStoreDbContext {
  store: Store;
  engine: Engine;
}

export interface TestStoreDbOptions {
  leaseSeconds?: number;
  repository?: string;
  principals?: Principal[];
  storeOptions?: ConstructorParameters<typeof Store>[1] & { migrated?: boolean };
  /** GY-5609: 'required' leaves a submitted head unchecked, as in production; by default a head is submitted as one its Builder's trial check passed on. */
  builderCheck?: 'required';
}

export interface OpenedTestStore extends TestStoreDbContext {
  close: () => Promise<void>;
}

/**
 * Provision an initialized Store and Engine on a fresh database without importing the HTTP server.
 */
export async function openTestStore(
  label: string,
  options: TestStoreDbOptions = {},
): Promise<OpenedTestStore> {
  const store = await withDatabase(label, options.storeOptions);
  try {
    await store.init();
    const engine = new Engine(store, options.leaseSeconds ?? 120, options.repository ?? 'owner/project');
    if (options.principals) engine.principals = options.principals;
    if (options.builderCheck !== 'required') checkedSubmissions(engine);
    return { store, engine, close: () => store.close() };
  } catch (error) {
    await store.close().catch(() => {});
    throw error;
  }
}

/**
 * Provision an initialized Store and Engine in `before`, then close the store in `after`.
 */
export function useTestStore(
  label: string,
  options: TestStoreDbOptions,
  ready: (ctx: TestStoreDbContext) => Promise<void> | void,
) {
  let opened: OpenedTestStore | undefined;
  before(async () => {
    opened = await openTestStore(label, options);
    await ready({ store: opened.store, engine: opened.engine });
  });
  after(async () => { await opened?.close(); });
}
