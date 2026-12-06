import type { E2eServe } from '../model/repository-policy.js';
import { freePort } from '../serve-app.js';

/** Resolve a local serve's port once, for both its command and readiness URL. */
export async function resolveServePort<T extends E2eServe>(serve: T, env: Record<string, string>): Promise<{ serve: T; env: Record<string, string> }> {
  if (!serve.url.includes('{port}') && !serve.command.includes('{port}')) return { serve, env };
  const port = String(await freePort());
  return { serve: { ...serve, url: serve.url.replaceAll('{port}', port), command: serve.command.replaceAll('{port}', port) },
    env: { ...env, PORT: port, MAINWORKS_SERVE_PORT: port, MAINWORKS_E2E_SERVE_PORT: port } };
}
