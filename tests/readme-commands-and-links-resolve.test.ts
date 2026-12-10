import { test } from 'node:test';
import assert from 'node:assert/strict';
import { execFileSync } from 'node:child_process';
import { readFileSync } from 'node:fs';
import { join } from 'node:path';
import { fileURLToPath } from 'node:url';

// GY-3925 (superseding GY-3886): the README is the owner-approved front door — opening with the
// bold promise, true badges only, plain sections, and every fenced command, inline CLI command
// and relative file link resolving on main.
// GY-5668: a link's anchor resolves too, and the page it opens carries the owner-approved text word for word.
const root = fileURLToPath(new URL('..', import.meta.url));
const read = (path: string) => readFileSync(join(root, path), 'utf8');
const tracked = new Set(execFileSync('git', ['ls-files'], { cwd: root, encoding: 'utf8' }).split('\n').filter(Boolean));
const searchTerms = ['AI coding agents', 'open-source', 'Claude Code', 'Codex', 'Gemini'];
const keywords = ['AI coding agents', 'open source', 'Claude Code', 'Codex', 'Gemini', 'self-hosted', 'code review', 'merge queue', 'autonomous'];
const sections = ['Why not just Claude Code or Codex?', 'What it looks like', 'How it works', 'Release check without smoke', 'Try it', 'How fast is it?', 'What to run it on', 'Run Mainworks on several machines', 'Is it safe to let AI coding agents do this?', 'Work with a factory from Slack', 'Learn more'];

// The page the README's first section links: its title, then the owner-approved section (GY-5668).
const whyMainworksExists = `## Why Mainworks exists

A coding agent such as Claude Code or Codex is a very fast developer with no team around it. It can write a feature in minutes. What it cannot do alone is everything around the code:

| Alone, an agent… | So someone must… | Mainworks… |
|---|---|---|
| grades its own work, with the blind spots that wrote it | review every change | has a different agent review each change and run its proof |
| tests its branch, not main after forty other changes landed | re-run tests after merging | tries every change on latest main, checks main again, and reverts the change that broke it |
| stops at a context limit, usage cap, crash or question | notice, restart and hand over | rotates sessions and accounts and relaunches the work where it stopped |
| forgets what yesterday's session learned | repeat the lesson | keeps a product brief, lessons and each item's history |
| collides with other agents on files, ports, databases and branches | serialise the agents | gives each change an owner, a lease and its own workspace |
| stops at the pull request | merge, release, watch and roll back | deploys only verified main, watches it, and rolls back |

Without that, adding agents raises output until you become the limit: reviewing, re-running and babysitting sessions.

"Software factory" is an old idea: turn software from one-off craft into a production line with defined stations, a quality check at each, and measured throughput. Mainworks applies it to AI agents. The agents are the workers; Mainworks is the line, and the records that prove each change was built, reviewed, tested and shipped. You set goals, spend money and grant access; agents decide everything else.`;

const help = execFileSync(process.execPath, ['--import', 'tsx', join(root, 'src/cli.ts'), '--help'], { cwd: root, encoding: 'utf8' });

/** Every fenced and inline command in FILE resolves; returns the inline `mainworks …` commands. */
function commandsResolve(file: string, text: string, manifest: any) {
  // Every fenced command resolves: the clone URL is this repository, npm scripts exist, node runs a tracked file, mainworks names a CLI command.
  const commands = [...text.matchAll(/```sh\n([^`]+)```/g)].flatMap(match => match[1]!.trim().split('\n')).flatMap(line => line.split(' && '));
  assert.ok(commands.length >= 5, `${file} commands checked: ${commands.length}`);
  for (const command of commands) {
    const [program, first, second] = command.trim().split(/\s+/);
    if (program === 'git' && first === 'clone') assert.equal(second, 'https://github.com/cryptob1/mainworks.git', command);
    else if (program === 'cd') assert.equal(first, manifest.name, command);
    else if (program === 'npm' && first === 'run') assert.ok(manifest.scripts[second!], `${command}: npm script ${second} exists`);
    else if (program === 'npm') assert.equal(first, 'ci', command);
    else if (program === 'node') assert.ok(tracked.has(first!), `${command}: ${first} is tracked`);
    else if (program === 'mainworks') assert.match(help, new RegExp(`^\\s+${first}\\b`, 'm'), `mainworks ${first} is in the CLI help`);
    else assert.fail(`unknown command in ${file}: ${command}`);
  }

  // Every inline `mainworks …` command names a command the CLI's help lists.
  const inline = [...text.matchAll(/`mainworks ([a-z][a-z-]*(?: [a-z][a-z-]*)?)[^`]*`/g)].map(match => match[1]!);
  assert.ok(inline.length >= 1, `${file} inline commands checked: ${inline.length}`);
  for (const command of inline) assert.match(help, new RegExp(`^\\s+${command.split(' ')[0]}\\b`, 'm'), `mainworks ${command} is in the CLI help`);
  return inline;
}

test('unit:readme-commands-and-links-resolve — the README opens with the promise, carries true badges, and every fenced command, inline CLI command and file link resolves', () => {
  const readme = read('README.md');
  const manifest = JSON.parse(read('package.json'));
  const lines = readme.split('\n');
  assert.equal(lines[0], '# Mainworks');
  const promise = lines[2]!.replace(/\*\*/g, '');
  assert.ok(promise.toLowerCase().includes('ai coding agents'), 'the promise says AI coding agents');
  assert.equal(manifest.description, promise, 'package.json description is the promise');
  for (const term of keywords) assert.ok(Array.isArray(manifest.keywords) && manifest.keywords.includes(term.toLowerCase()), `package.json keywords include ${term}`);

  assert.deepEqual([...readme.matchAll(/^## (.+)$/gm)].map(match => match[1]), sections);

  const steps = readme.split('\n## How it works\n')[1]!.split('\n## ')[0]!.trim().split('\n').filter(line => /^\d+\. /.test(line)).map(line => line.toLowerCase());
  ['goal', 'build', 'review', 'merge', 'deploy', 'watch'].forEach((step, index) => assert.ok(steps[index]?.includes(step), `step ${index + 1} is ${step}`));

  const early = `${readme.split(/\s+/).slice(0, 200).join(' ')}\n${lines.filter(line => line.startsWith('#')).join('\n')}`.toLowerCase();
  for (const term of searchTerms) assert.ok(early.includes(term.toLowerCase()), `${term} is in a heading or the first 200 words`);

  const badges = [...readme.matchAll(/img\.shields\.io\/badge\/([^)\s]+)/g)].map(match => decodeURIComponent(match[1]!));
  assert.deepEqual(badges.map(badge => badge.split('-')[0]), ['license', 'node'], 'badges are the license and Node version only');
  assert.ok(badges[0]!.includes(manifest.license.replace('-', ' ')), `the license badge says ${manifest.license}`);
  assert.ok(badges[1]!.includes(manifest.engines.node), `the Node badge says ${manifest.engines.node}`);
  assert.doesNotMatch(readme, /GY-\d+/, 'no internal ids');

  // Every relative file link names a tracked file, and a link's anchor names one of that file's headings.
  const links = [...readme.matchAll(/\]\(([^)\s]+)\)/g)].map(match => match[1]!).filter(target => !/^[a-z]+:/i.test(target));
  assert.ok(links.length >= 6, `links checked: ${links.length}`);
  for (const link of links) {
    const [file, anchor] = link.split('#');
    assert.ok(tracked.has(file!), `README links ${link}, which is a tracked file`);
    if (!anchor) continue;
    const headings = [...read(file!).matchAll(/^#{1,6} (.+)$/gm)].map(match => match[1]!.toLowerCase().replace(/[^\p{L}\p{N}\s-]/gu, '').trim().replace(/\s+/g, '-'));
    assert.ok(headings.includes(anchor), `README link ${link} resolves: ${file} has a heading with that anchor`);
  }
  assert.ok(links.includes('docs/how-mainworks-works.md#why-mainworks-exists'), 'the README links the Why Mainworks exists section of the how-it-works page');

  const inline = commandsResolve('README.md', readme, manifest);
  assert.ok(inline.some(found => found.startsWith('doctor')), 'the README names mainworks doctor');
});

test('unit:readme-commands-and-links-resolve — docs/how-mainworks-works.md opens with the owner-approved Why Mainworks exists section, word for word', () => {
  assert.equal(read('docs/how-mainworks-works.md'), `# How Mainworks works\n\n${whyMainworksExists}\n`);
});

// GY-3940: the getting-started guide's commands resolve the same way; its links and anchors are checked by setup-guide-is-the-approved-text.
test('unit:readme-commands-and-links-resolve — every fenced and inline command in docs/setup.md resolves, and it names mainworks doctor', () => {
  const inline = commandsResolve('docs/setup.md', read('docs/setup.md'), JSON.parse(read('package.json')));
  assert.ok(inline.some(found => found.startsWith('doctor')) && inline.some(found => found.startsWith('host add')), 'docs/setup.md names mainworks doctor and host add');
});
