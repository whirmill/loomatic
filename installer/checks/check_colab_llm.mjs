#!/usr/bin/env node
// Installed Pi SDK validation with a temporary HOME; no auth, sockets or paid calls.
import assert from 'node:assert/strict';
import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import {createRequire} from 'node:module';
import {execFileSync} from 'node:child_process';
import {fileURLToPath, pathToFileURL} from 'node:url';
import {resolvePiSdk} from '../../tests/pi-testkit/pi_sdk.mjs';

const repo = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '../..');
const sdkPath = resolvePiSdk();
const require = createRequire(path.join(sdkPath, 'package.json'));
const {createJiti} = await import(pathToFileURL(require.resolve('jiti')));
const sdk = await import(pathToFileURL(path.join(sdkPath, 'dist/index.js')));
const home = fs.realpathSync(fs.mkdtempSync(path.join(os.tmpdir(), 'colab-llm-ui-')));
const previousHome = process.env.HOME;
const previousAgent = process.env.PI_CODING_AGENT_DIR;
const previousColab = process.env.COLAB_BIN;
const previousSession = process.env.COLAB_LLM_SESSION;
const previousFetch = globalThis.fetch;
const hooks = new Map();
const commands = new Map();
const notices = [];
const statuses = [];
const widgets = [];
try {
  process.env.HOME = home;
  process.env.PI_CODING_AGENT_DIR = path.join(home, 'custom-agent');
  process.env.COLAB_LLM_SESSION = 'llm';
  process.env.COLAB_BIN = path.join(home, '.local/bin/colab');
  globalThis.fetch = () => {throw new Error('Network forbidden in Colab check');};
  execFileSync('python3', [path.join(repo, 'installer/sync.py'), 'install', '--yes',
    '--home', home, '--packages', 'colab-llm', '--dependencies', 'none', '--skip-dependency-install'],
  {env: {...process.env, COLAB_LLM_PORT: '18000', UV_PYTHON_DOWNLOADS: 'never'}, stdio: ['ignore', 'pipe', 'pipe']});
  // Installing the component enables its extension alone: Pi's loader, on these settings, loads only /colab (and
  // /candor, its alias).
  const settings = JSON.parse(fs.readFileSync(path.join(process.env.PI_CODING_AGENT_DIR, 'settings.json'), 'utf8'));
  assert.deepEqual(settings.packages.filter(p => (p.source ?? p) === './packages/pi-gpu'),
    [{source: './packages/pi-gpu', extensions: ['colab/index.ts']}]);
  const kitLoader = new sdk.DefaultResourceLoader({cwd: home, agentDir: process.env.PI_CODING_AGENT_DIR, noSkills: true,
    noThemes: true, settingsManager: sdk.SettingsManager.inMemory({packages: settings.packages}, {projectTrusted: false})});
  kitLoader.packageManager.installParsedSource = async () => {throw new Error('No installs');};
  await kitLoader.reload({projectTrusted: false});
  assert.deepEqual(kitLoader.getExtensions().errors, []);
  assert.deepEqual(kitLoader.getExtensions().extensions.flatMap(e => [...e.commands.keys()]).sort(), ['candor', 'colab']);
  const {ReadOnlyAuthStorage} = await import(pathToFileURL(path.join(sdkPath, 'dist/core/auth-storage.js')));
  const runtime = await sdk.ModelRuntime.create({
    credentials: new ReadOnlyAuthStorage(path.join(home, 'absent-auth.json')),
    modelsPath: path.join(process.env.PI_CODING_AGENT_DIR, 'models.json'),
    allowModelNetwork: false, refreshOnCreate: false,
    modelsStore: {read: async () => undefined, write: async () => {throw new Error('Cache write forbidden');},
      delete: async () => {throw new Error('Cache delete forbidden');}},
  });
  await runtime.refresh({allowNetwork: false});
  const registry = new sdk.ModelRegistry(runtime);
  assert.equal(registry.getError(), undefined);
  const models = registry.getAll().filter(model => model.provider === 'colab');
  assert.equal(models.length, 4);
  assert.ok(models.every(model => model.baseUrl === 'http://127.0.0.1:18000/v1'));
  assert.equal(registry.getAvailable().filter(model => model.provider === 'colab').length, 4);
  // Fake mux, mux-job, Colab and SSH executables record arguments (mux-job with its MUX_BACKEND) but never
  // allocate, connect or run the job: mux-job's state file says how the job is.
  const calls = path.join(home, 'fake-calls.jsonl');
  const jobState = path.join(home, 'fake-mux-job-state');
  const failStop = path.join(home, 'fake-mux-job-stop-fails');
  const fakes = {
    mux: `console.log(JSON.stringify({backend: 'herdr'}));\n`,
    'mux-job': `const p=${JSON.stringify(jobState)}; if(args[0]==='run') fs.writeFileSync(p, 'running'); ` +
      `if(args[0]==='stop') { if(fs.existsSync(${JSON.stringify(failStop)})) process.exit(1); fs.writeFileSync(p, 'stopped'); } ` +
      `if(args[0]==='status') { if(!fs.existsSync(p)) {console.error('mux-job status: no job named ' + args[1]); process.exit(1);} ` +
      `console.log(JSON.stringify({jobs: [{name: args[1], state: fs.readFileSync(p, 'utf8')}]})); }\n`,
    colab: 'console.log("fake stop requested");\n',
    ssh: 'process.exit(7);\n',
  };
  for (const [binary, body] of Object.entries(fakes)) {
    const name = binary === 'mux-job' ? `${binary}@\${process.env.MUX_BACKEND ?? ''}` : binary;
    fs.writeFileSync(path.join(home, '.local/bin', binary), `#!${process.execPath}\n` +
      `const fs = require('node:fs'); const args = process.argv.slice(2);\n` +
      `fs.appendFileSync(${JSON.stringify(calls)}, JSON.stringify([\`${name}\`, ...args]) + '\\n');\n` + body, {mode: 0o755});
  }
  const jiti = createJiti(import.meta.url, {moduleCache: false, fsCache: false});
  // The installed copy, as Pi loads it: the component also installs the shared runner its index.ts imports.
  const installed = path.join(process.env.PI_CODING_AGENT_DIR, 'packages');
  assert.deepEqual(fs.readFileSync(path.join(installed, 'pi-gpu/gpu-job.ts')),
    fs.readFileSync(path.join(repo, 'pi-packages/pi-gpu/gpu-job.ts')));
  const {default: extension, completions} = await jiti.import(path.join(installed, 'pi-gpu/colab/index.ts'));
  let switched = 0;
  extension({on: (event, handler) => hooks.set(event, handler),
    registerCommand: (name, definition) => commands.set(name, definition),
    setModel: () => {switched++;}});
  assert.deepEqual([...commands.keys()], ['candor', 'colab']);
  assert.equal(commands.get('colab').getArgumentCompletions, completions);
  assert.ok(completions('up ').some(item => item.value === 'up test-t4'));
  assert.equal(completions('unknown').length, 0);
  const ctx = {hasUI: true, ui: {notify: (...v) => notices.push(v),
    setStatus: (...v) => statuses.push(v), setWidget: (...v) => widgets.push(v),
    confirm: async () => false, editor: async () => undefined}, modelRegistry: registry};
  await hooks.get('session_start')({}, ctx);
  assert.deepEqual(statuses, [], 'idle startup must not register a persistent footer hint');
  assert.deepEqual(widgets, [], 'idle startup must not display a job widget');
  assert.equal(fs.existsSync(path.join(home, '.local/state/colab-llm')), false);
  const command = args => commands.get('colab').handler(args, ctx);
  await command('up test-t4'); // declined confirmation must not spawn anything
  await command('start A100');
  await command('status');
  await command('up unknown');
  await command('unknown');
  assert.equal(fs.existsSync(path.join(home, '.local/state/colab-llm')), false);
  assert.equal(switched, 0);
  assert.equal(fs.existsSync(calls), false);
  ctx.ui.confirm = async () => true;
  await command('up test-t4');
  const jobPath = path.join(home, '.local/state/colab-llm/job-llm.json');
  assert.equal(fs.existsSync(jobPath), true);
  const info = JSON.parse(fs.readFileSync(jobPath, 'utf8'));
  assert.match(info.run, /^colab-llm-llm-\d+-\d+$/);
  assert.deepEqual([info.job, info.backend], ['colab-llm', 'herdr']);
  assert.ok(widgets.some(([key, lines]) => key === 'colab' && lines?.[0] === 'colab up test-t4'),
    'active jobs must still display their progress widget');
  await command('up test-t4'); // cannot launch over an existing active job
  await command('stop'); // cancels precisely the task and stops via CLI despite SSH failure
  assert.equal(fs.existsSync(jobPath), false);
  assert.deepEqual(widgets.at(-1), ['colab', undefined], 'stopping must clear the job widget');
  const recorded = fs.readFileSync(calls, 'utf8').trim().split('\n').map(line => JSON.parse(line));
  const starts = recorded.filter(call => call[0].startsWith('mux-job@') && call[1] === 'run');
  assert.equal(starts.length, 1);
  assert.deepEqual(starts[0].slice(0, 3), ['mux-job@herdr', 'run', 'colab-llm']);
  assert.deepEqual(starts[0].slice(-3), [path.join(home, '.local/bin/colab-llm'), 'up', 'test-t4']);
  // Every later mux-job call names the job and stays on the backend it started on, the launcher's stop included.
  assert.ok(recorded.filter(call => call[0].startsWith('mux-job')).every(call => call[0] === 'mux-job@herdr' && call[2] === 'colab-llm'));
  assert.ok(recorded.some(call => call.join(' ') === 'mux-job@herdr stop colab-llm'));
  assert.deepEqual(recorded.filter(call => call[0] === 'colab'), [['colab', 'stop', '-s', 'llm']]);
  assert.equal(switched, 0);
  await command('up test-t4');
  const survivingJob = JSON.parse(fs.readFileSync(jobPath, 'utf8'));
  fs.writeFileSync(failStop, 'simulate cancellation failure');
  await command('stop');
  assert.equal(fs.existsSync(jobPath), true, 'retain the cleanup handle after failed cancellation');
  assert.equal(fs.existsSync(path.join(home, '.local/state/colab-llm', `cancel-${survivingJob.run}`)), true);
  assert.ok(notices.some(([message]) => message.includes('Local deletion not confirmed')));
  const failedCancelCalls = fs.readFileSync(calls, 'utf8').trim().split('\n').map(line => JSON.parse(line));
  assert.equal(failedCancelCalls.filter(call => call[0] === 'colab' && call[1] === 'stop').length, 2, 'remote stop still attempted');
  fs.rmSync(failStop);
  await command('stop');
  assert.equal(fs.existsSync(jobPath), false);
  // A stale successful job from an earlier Pi must not switch away from the current model.
  fs.writeFileSync(jobPath, JSON.stringify({...survivingJob, command: 'up', args: ['up', 'test-t4']}));
  fs.writeFileSync(path.join(home, '.local/state/colab-llm/job-llm.log'), '[colab-llm] exit 0\n');
  await hooks.get('session_start')({}, ctx);
  assert.deepEqual(statuses, [], 'reattaching a job must not restore the static footer hint');
  for (let i = 0; i < 100 && fs.existsSync(jobPath); i++) await new Promise(resolve => setTimeout(resolve, 10));
  assert.equal(fs.existsSync(jobPath), false);
  assert.equal(switched, 0, 'stale reattached completion must not select an unverified model');
  await command('profiles'); // local-only profile listing
  assert.ok(notices.some(([message]) => message.includes('test-t4')));
  const event = {systemPromptOptions: {sections: {}}};
  await hooks.get('before_agent_start')(event, {...ctx, model: {provider: 'personal'}});
  assert.deepEqual(event.systemPromptOptions.sections, {});
  await hooks.get('before_agent_start')(event, {...ctx, model: {provider: 'colab'}});
  assert.match(event.systemPromptOptions.sections.candor, /honest opinion/);
  await commands.get('candor').handler('off', ctx);
  const off = {systemPromptOptions: {sections: {}}};
  await hooks.get('before_agent_start')(off, {...ctx, model: {provider: 'colab'}});
  assert.deepEqual(off.systemPromptOptions.sections, {});
  await commands.get('candor').handler('on', ctx);
  await hooks.get('session_shutdown')({}, ctx);
  console.log('Colab Pi SDK/provider and offline extension checks passed');
} finally {
  globalThis.fetch = previousFetch;
  if (previousHome === undefined) delete process.env.HOME; else process.env.HOME = previousHome;
  if (previousAgent === undefined) delete process.env.PI_CODING_AGENT_DIR; else process.env.PI_CODING_AGENT_DIR = previousAgent;
  if (previousColab === undefined) delete process.env.COLAB_BIN; else process.env.COLAB_BIN = previousColab;
  if (previousSession === undefined) delete process.env.COLAB_LLM_SESSION; else process.env.COLAB_LLM_SESSION = previousSession;
  fs.rmSync(home, {recursive: true, force: true});
}
