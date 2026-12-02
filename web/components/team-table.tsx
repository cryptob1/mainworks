import { useState } from 'react';
import type { FleetView } from '../../src/model/registry';

/** The roles a person picks an agent for, in the words the dashboard uses; the rest sit under "More roles". */
export const teamRoles = [
  { role: 'master', label: 'Master', does: 'Plans the work, assigns it and decides.' },
  { role: 'worker', label: 'Builder', does: 'Writes the code, and reworks it when a check or staging e2e fails.' },
  { role: 'reviewer', label: 'Reviewer', does: 'Reviews each change before it is delivered.' },
] as const;
export const moreTeamRoles = [
  { role: 'producer', label: 'Producer', does: 'Produces proof (tests, screenshots) for a change.' },
  { role: 'caretaker', label: 'Caretaker', does: 'Watches the install and repairs what it can.' },
] as const;

/** Models offered for a runtime beyond the ones the registry already names: the current Claude models for Claude Code. */
export const suggestedModels: Record<string, readonly string[]> = {
  claude: ['claude-opus-5-5', 'claude-sonnet-5-5', 'claude-haiku-5-5', 'claude-fable-5-2'],
};

type Api = (path: string, body?: unknown) => Promise<any>;
interface Choice { account: string; model: string }

/** What each role runs now: its first account and the model its policy names ('' = the account's own). */
export function currentChoice(fleet: FleetView, role: string): Choice {
  const entry = fleet.roles.find(item => item.role === role);
  const modelName = entry?.policy?.model ?? '';
  const model = fleet.models.find(item => item.name === modelName);
  return { account: entry?.accounts[0] ?? '', model: model?.id ?? modelName };
}

/** The models a role on `account` can run: the registry's models for its runtime, plus the suggested ones, by the identifier passed to the runtime. */
export function modelOptions(fleet: FleetView, account: string): string[] {
  const runtime = fleet.accounts.find(item => item.name === account)?.runtime ?? '';
  const kind = fleet.runtimes.find(item => item.name === runtime)?.launch.kind ?? runtime;
  const own = fleet.accounts.filter(item => item.runtime === runtime && item.modelId).map(item => item.modelId!);
  const named = fleet.models.filter(model => model.id && (kind !== 'claude' || model.id.startsWith('claude'))).map(model => model.id!);
  return [...new Set([...(suggestedModels[kind] ?? []), ...own, ...(kind === 'claude' ? [] : named)])];
}

/**
 * The Team table: one row per role, each with the account that runs it and the model it uses. Saving
 * a row records the model (when the registry has none by that identifier) and sets the role to that
 * one account, keeping its concurrency and launch flags; every change carries a reason, as any
 * registry write does.
 */
export function TeamTable({ fleet, api, onSaved, canEdit }: { fleet: FleetView; api: Api; onSaved: () => Promise<void> | void; canEdit: boolean }) {
  const accounts = fleet.accounts.filter(account => account.enabled);
  const [choices, setChoices] = useState<Record<string, Choice>>({});
  const [state, setState] = useState<Record<string, { busy?: boolean; error?: string; saved?: boolean }>>({});
  const choice = (role: string) => choices[role] ?? currentChoice(fleet, role);
  const save = async (role: string, label: string) => {
    const { account, model } = choice(role);
    setState(current => ({ ...current, [role]: { busy: true } }));
    try {
      if (!account) throw new Error(`Pick an account for the ${label}.`);
      let modelName: string | null = null;
      if (model) {
        modelName = fleet.models.find(item => item.id === model || item.name === model)?.name ?? model;
        if (!fleet.models.some(item => item.name === modelName)) {
          await api('agent-registry/models', { model: { name: modelName, id: model, cost: { inputPerMTok: null, outputPerMTok: null }, capability: { tier: 'strong', contextTokens: null } }, reason: `Team: ${label} runs ${model}` });
        }
      }
      const existing = fleet.roles.find(item => item.role === role);
      const policy = { args: existing?.policy?.args ?? [], tools: existing?.policy?.tools ?? [], model: modelName };
      await api('agent-registry/roles', { role: { name: role, accounts: [account], concurrency: existing?.concurrency ?? (role === 'master' ? 1 : 2), policy }, reason: `Team: ${label} runs on ${account}${model ? ` with ${model}` : ''}` });
      setChoices(current => { const next = { ...current }; delete next[role]; return next; });
      setState(current => ({ ...current, [role]: { saved: true } }));
      await onSaved();
    } catch (error) { setState(current => ({ ...current, [role]: { error: (error as Error).message } })); }
  };
  const row = ({ role, label, does }: { role: string; label: string; does: string }) => {
    const picked = choice(role), current = currentChoice(fleet, role), changed = picked.account !== current.account || picked.model !== current.model;
    const status = state[role], models = modelOptions(fleet, picked.account);
    return <tr key={role} data-team-role={role}>
      <th scope="row"><strong>{label}</strong><br/><small className="muted">{does}</small></th>
      <td data-label="Account"><select aria-label={`${label} account`} disabled={!canEdit} value={picked.account} onChange={event => setChoices(all => ({ ...all, [role]: { account: event.target.value, model: '' } }))}>
        <option value="">Pick an account</option>
        {accounts.map(account => <option key={account.name} value={account.name}>{account.name} · {account.runtime}{account.loggedIn === false ? ' (not logged in)' : ''}</option>)}
      </select></td>
      <td data-label="Model"><select aria-label={`${label} model`} disabled={!canEdit || !picked.account} value={picked.model} onChange={event => setChoices(all => ({ ...all, [role]: { ...picked, model: event.target.value } }))}>
        <option value="">The account's own model</option>
        {[...new Set([...models, ...(picked.model ? [picked.model] : [])])].map(model => <option key={model} value={model}>{model}</option>)}
      </select></td>
      <td>{canEdit && <button disabled={!changed || status?.busy} onClick={() => void save(role, label)}>{status?.busy ? 'Saving…' : 'Save'}</button>}
        {status?.error && <p role="alert" className="amber">{status.error}</p>}
        {status?.saved && !changed && <small className="muted" role="status">Saved</small>}</td>
    </tr>;
  };
  return <div className="team-table" data-team>
    {!accounts.length && <p className="amber">No account is connected yet: connect one above, then pick it here.</p>}
    <table className="table"><thead><tr><th>Role</th><th>Account</th><th>Model</th><th/></tr></thead>
      <tbody>{teamRoles.map(row)}</tbody></table>
    <details><summary>More roles</summary>
      <table className="table"><tbody>{moreTeamRoles.map(row)}</tbody></table>
    </details>
  </div>;
}
