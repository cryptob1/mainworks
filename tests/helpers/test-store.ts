import { after, before } from 'node:test';
import { listen } from './http-server.js';
import { openTestStore, type OpenedTestStore, type TestStoreDbContext, type TestStoreDbOptions } from './test-store-db.js';
import type { server } from '../../src/server.js';

interface TestStoreContext extends TestStoreDbContext {
  http: ReturnType<typeof server>;
  url: string;
}

interface TestStoreOptions extends TestStoreDbOptions {
  credentials?: Parameters<typeof server>[1];
  serverOptions?: Parameters<typeof server>[2];
}

/**
 * Provision an initialized Store, Engine and (when `credentials` is given) local HTTP server
 * in `before`, then close them in `after`.
 */
export function useTestStore(
  label: string,
  options: TestStoreOptions,
  ready: (ctx: TestStoreContext) => Promise<void> | void,
) {
  let opened: OpenedTestStore | undefined;
  let closeHttp: (() => Promise<void>) | undefined;
  before(async () => {
    opened = await openTestStore(label, options);
    let url = '', http: ReturnType<typeof server> | undefined;
    if (options.credentials) {
      const { server } = await import('../../src/server.js');
      const bound = await listen(server(opened.engine, options.credentials, options.serverOptions));
      http = bound.server; url = bound.url; closeHttp = bound.close;
    }
    await ready({ store: opened.store, engine: opened.engine, http: http!, url });
  });
  after(async () => {
    try { await closeHttp?.(); } finally { await opened?.close(); }
  });
}
