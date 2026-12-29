// Host-owned terminal lifecycle, shared by the local server and the compose bridge.
import { createInterface } from 'node:readline';
import { readFile } from 'node:fs/promises';
import { runChild, ChildProcessError } from '../child-runner.js';
import { daemonStatePath, masterSessionSchema, masterSessionState } from '../daemon/state.js';
import type { MasterConfig } from './profiles.js';
import { herdrCall, herdrInvocation, herdrTarget, herdrTerminalArgs, observeHerdrAgents } from './herdr.js';
import { readSessionScreenOrError } from './prompt-delivery.js';

interface TerminalSession { account: string | null; runtime: string | null; pane: string | null; state: string; since?: string | null }
export type SessionReader = () => Promise<TerminalSession>;
export const terminalSessionReader = (config: () => MasterConfig): SessionReader => async () => {
  const master = masterSessionSchema.parse(JSON.parse(await readFile(daemonStatePath(config()), 'utf8').catch(error => { if (error.code === 'ENOENT') return '{}'; throw error; })).master ?? {});
  const runtime = master.agentName ? await observeHerdrAgents(undefined, null) : null;
  const agent = runtime?.agents.find(agent => agent.name === master.agentName || agent.pane_id === master.pane);
  const screen = master.agentName ? (await readSessionScreenOrError(agent?.pane_id ?? master.agentName)).screen : undefined;
  return { account: master.account, runtime: master.runtime, pane: master.pane, state: masterSessionState(master, Date.now(), agent, screen), since: master.startedAt };
};
export interface TerminalRequest { control: boolean; pane: string | null; master?: boolean; cols: string; rows: string }
export interface TerminalHandlers { line(line: string): void; exit(reason: string): void }
export interface TerminalStream { send(command: unknown): void; end(): Promise<void> }

const missingHerdrMessage = 'herdr is not installed where the server runs, and no host supervisor is connected to stream it';
const herdrNotRunningMessage = 'herdr server is not running where the server runs, and no host supervisor is connected to stream it';
const herdrUnsupportedMessage = 'herdr could not start the terminal session where the server runs, and no host supervisor is connected to stream it';

function mappedHerdrError(detail: string): string | null {
  if (/\bspawn\s+\S*herdr\b.*\bENOENT\b|herdr: command not found|command not found: herdr/i.test(detail)) return missingHerdrMessage;
  if (/\bserver_not_running\b|herdr server is not running|cannot connect to herdr|herdr\.sock|socket.*(?:ENOENT|ECONNREFUSED|not found|No such file|missing|unset)|(?:ENOENT|ECONNREFUSED|No such file).*socket/i.test(detail)) return herdrNotRunningMessage;
  if (/\bUnknownCommand\b|unknown command|unrecognized subcommand/i.test(detail)) return herdrUnsupportedMessage;
  return null;
}

export function formatTerminalError(error: unknown, fallback?: string): string {
  const code = error instanceof ChildProcessError
    ? (error.cause as NodeJS.ErrnoException | undefined)?.code
    : (error as NodeJS.ErrnoException | undefined)?.code;
  if (code === 'ENOENT') return missingHerdrMessage;
  const detail = error instanceof ChildProcessError
    ? [error.message, error.stderr, error.stdout].filter(Boolean).join('\n')
    : error instanceof Error ? error.message : String(error ?? '');
  const fallbackMessage = fallback ?? (error instanceof Error ? error.message : String(error ?? '')).trim();
  return mappedHerdrError(detail) ?? (fallbackMessage || 'herdr terminal session ended');
}

export function terminalStream(request: TerminalRequest, handlers: TerminalHandlers, session?: SessionReader, instance = herdrTarget(), refreshMs = 1_000): TerminalStream {
  let child: import('node:child_process').ChildProcess | undefined;
  const pendingInput: unknown[] = [];
  let stopped = false, previous = '', pane: string | null | undefined;
  let timer: ReturnType<typeof setTimeout> | undefined, retryTimer: ReturnType<typeof setTimeout> | undefined;
  let closing: Promise<void> = Promise.resolve();
  const abort = new AbortController();
  const emit = (value: unknown) => { if (!stopped) handlers.line(JSON.stringify(value)); };
  const detach = (): Promise<void> => {
    pendingInput.length = 0;
    const old = child;
    child = undefined;
    if (!old) return closing;
    const closed = old.exitCode !== null || old.signalCode !== null
      ? Promise.resolve()
      : new Promise<void>(done => { old.once('close', () => done()); old.once('error', () => done()); });
    old.stdin?.end();
    const kill = setTimeout(() => old.kill(), 1_000);
    kill.unref();
    const done = closed.finally(() => clearTimeout(kill));
    closing = closing.then(() => done);
    return done;
  };
  const refresh = async () => {
    try {
      const current = request.master && session ? await session() : { pane: request.pane, account: null, runtime: null, state: request.pane ? 'unknown' : 'absent' };
      if (stopped) return;
      const serialized = JSON.stringify(current);
      if (serialized !== previous) { emit({ type: previous ? 'session' : 'hello', session: current, pane: current.pane, mode: request.control ? 'control' : 'observe' }); previous = serialized; }
      if (pane !== current.pane) {
        detach(); pane = current.pane;
        if (pane) {
          // Reattach replaces the browser buffer with this bounded history. Herdr's first live
          // frame redraws the screen; it does not append a second history snapshot.
          const history = await herdrCall(runChild, ['pane', 'read', pane, '--source', 'recent', '--lines', '1000', '--ansi'], { signal: abort.signal, timeoutMs: 5_000 }, instance);
          if (stopped) return;
          emit({ type: 'scrollback', data: history });
          const { spawn } = await import('node:child_process');
          if (stopped) return;
          // A read-only viewer still sizes the pane so the agent draws at the page's width (GY-3313): it
          // controls the pane when no other stream does (the server never forwards its input), and watches
          // when one does. The operator's stream takes over.
          const open = (mode: 'takeover' | 'control' | 'observe', retried = false) => {
            const call = herdrInvocation(herdrTerminalArgs(mode, pane!, request.cols, request.rows), instance);
            const opened = child = spawn(call.command, call.args, { env: call.env ?? process.env, stdio: ['pipe', 'pipe', 'pipe'] });
            let stderr = '', lastLine = '';
            opened.stderr!.on('data', chunk => { stderr = `${stderr}${chunk}`.slice(-300); });
            opened.on('error', error => { if (child === opened && !stopped) handlers.exit(formatTerminalError(error)); });
            // 'close', not 'exit': Node may report the exit before the stream's last lines are read, and a
            // refusal it printed ("already has an attached client") must be handled, not taken for a failure (GY-3453).
            opened.on('close', code => {
              if (child === opened && !stopped) {
                const detail = stderr.trim();
                const fallback = detail || `herdr exited with code ${code}`;
                handlers.exit(formatTerminalError(code && lastLine ? `${detail}\n${lastLine}` : detail, fallback));
              }
            });
            createInterface({ input: opened.stdout! }).on('line', line => {
              if (child !== opened || stopped) return;
              lastLine = line.slice(0, 300);
              if (mode === 'control' && line.includes('already has an attached client')) {
                child = undefined; opened.stdin?.end();
                if (retried) return open('observe');
                // The holder may be a stream that is just leaving (a reconnect's own previous stream, or a
                // closed page's), which detach ends within a second: ask once more after that before
                // watching at another stream's size for good (GY-3372).
                const target = pane;
                retryTimer = setTimeout(() => { if (!stopped && !child && pane === target) open('control', true); }, 2_000);
                return;
              }
              handlers.line(line);
            });
            for (const command of pendingInput.splice(0)) opened.stdin!.write(`${JSON.stringify(command)}\n`);
          };
          open(request.control ? 'takeover' : 'control');
        }
      }
    } catch (error) { if (!stopped) handlers.exit(formatTerminalError(error)); }
    if (!stopped && request.master) timer = setTimeout(refresh, refreshMs);
  };
  void refresh();
  return {
    send: (command: any) => {
      if (command.type === 'terminal.resize') { request.cols = String(command.cols); request.rows = String(command.rows); }
      if (child?.stdin?.writable) child.stdin.write(`${JSON.stringify(command)}\n`);
      // The hello can arrive while history is loading; keep those first keystrokes.
      else if (pane && !stopped && command.type === 'terminal.input') pendingInput.push(command);
    },
    end: () => { stopped = true; clearTimeout(timer); clearTimeout(retryTimer); abort.abort(); return detach(); },
  };
}
