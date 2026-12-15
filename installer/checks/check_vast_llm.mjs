#!/usr/bin/env node
// Installed Pi SDK validation of the /vast package with a temporary HOME; no auth, network, Vast calls or rentals.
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
const home = fs.realpathSync(fs.mkdtempSync(path.join(os.tmpdir(), 'vast-llm-ui-')));
const previousHome = process.env.HOME;
const previousAgent = process.env.PI_CODING_AGENT_DIR;
const previousFetch = globalThis.fetch;
const hooks = new Map();
const commands = new Map();
const notices = [];
const widgets = [];
const wait = async (condition, label) => {
  for (let i = 0; i < 300 && !condition(); i++) await new Promise(resolve => setTimeout(resolve, 10));
  assert.ok(condition(), label);
};
try {
  process.env.HOME = home;
  process.env.PI_CODING_AGENT_DIR = path.join(home, 'custom-agent');
  globalThis.fetch = () => {throw new Error('Network forbidden in Vast check');};
  execFileSync('python3', [path.join(repo, 'installer/sync.py'), 'install', '--yes',
    '--home', home, '--packages', 'vast-llm', '--dependencies', 'none', '--skip-dependency-install'],
  {env: {...process.env, VAST_LLM_PORT: '18081', UV_PYTHON_DOWNLOADS: 'never'}, stdio: ['ignore', 'pipe', 'pipe']});
  const settings = JSON.parse(fs.readFileSync(path.join(process.env.PI_CODING_AGENT_DIR, 'settings.json'), 'utf8'));
  // Installing the component enables its extension alone: Pi's loader, on these settings, loads only /vast.
  assert.deepEqual(settings.packages.filter(p => (p.source ?? p) === './packages/pi-gpu'),
    [{source: './packages/pi-gpu', extensions: ['vast/index.ts']}]);
  const kitLoader = new sdk.DefaultResourceLoader({cwd: home, agentDir: process.env.PI_CODING_AGENT_DIR, noSkills: true,
    noThemes: true, settingsManager: sdk.SettingsManager.inMemory({packages: settings.packages}, {projectTrusted: false})});
  kitLoader.packageManager.installParsedSource = async () => {throw new Error('No installs');};
  await kitLoader.reload({projectTrusted: false});
  assert.deepEqual(kitLoader.getExtensions().errors, []);
  assert.deepEqual(kitLoader.getExtensions().extensions.flatMap(e => [...e.commands.keys()]), ['vast']);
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
  const models = registry.getAll().filter(model => model.provider === 'vast');
  // One Pi model per served name (long-context profiles serve <model>-1m), with the smallest per-slot
  // window its profiles serve; each Pi alias is one more served name <served>-<suffix> with its own window.
  const doc = JSON.parse(fs.readFileSync(path.join(repo, 'tools/gpu/providers/vast/profiles.json'), 'utf8'));
  const windows = new Map();
  for (const p of Object.values(doc.profiles)) {
    const served = p.served ?? p.model;
    for (const [id, window] of [[served, p.ctx_per_slot],
      ...(p.pi_aliases ?? []).map(alias => [`${served}-${alias.suffix}`, alias.context_window])]) {
      windows.set(id, Math.min(windows.get(id) ?? Infinity, window));
    }
  }
  assert.deepEqual(models.map(model => [model.id, model.baseUrl, model.contextWindow]),
    [...windows].map(([id, window]) => [id, 'http://127.0.0.1:18081/v1', window]));
  assert.equal(models.length, 33);
  assert.equal(models.find(model => model.id === 'glm-5.3-flash-abl-1m').contextWindow, 1048576);
  const qwen4Fp8 = models.find(model => model.id === 'qwen4-35b-a3b-heretic-fp8-1m');
  assert.equal(qwen4Fp8.contextWindow, 1048576);
  assert.equal(qwen4Fp8.name, 'Qwen4 35B-A3B Heretic abliterated (BF16→FP8) (Vast) 1M');
  // Orchestrator and lane aliases: the same server (base URL), their own window, so Pi compacts lanes earlier.
  const orch = models.find(model => model.id === 'qwen4-35b-a3b-heretic-fp8-1m-orch');
  const lane = models.find(model => model.id === 'qwen4-35b-a3b-heretic-fp8-1m-lane');
  assert.equal(orch.contextWindow, 1048576);
  assert.equal(orch.name, 'Qwen4 35B-A3B Heretic abliterated (BF16→FP8) (Vast) orchestrator 1M');
  assert.equal(lane.contextWindow, 262144);
  assert.equal(lane.name, 'Qwen4 35B-A3B Heretic abliterated (BF16→FP8) (Vast) lane 256k');
  assert.equal(lane.baseUrl, qwen4Fp8.baseUrl);
  assert.equal(lane.maxTokens, qwen4Fp8.maxTokens);
  // Fake launcher, mux and mux-job record arguments; mux-job never runs the job (its state file says how it is).
  const calls = path.join(home, 'fake-calls.jsonl');
  const jobState = path.join(home, 'fake-mux-job-state');
  const fakes = {
    'vast-llm': `console.log('[vast-llm] fake ' + args.join(' '));\n`,
    mux: `console.log(JSON.stringify({backend: 'rex'}));\n`,
    'mux-job': `const p=${JSON.stringify(jobState)}; if(args[0]==='run') fs.writeFileSync(p, 'running'); ` +
      `if(args[0]==='stop') fs.writeFileSync(p, 'stopped'); ` +
      `if(args[0]==='status') { if(!fs.existsSync(p)) {console.error('mux-job status: no job named ' + args[1]); process.exit(1);} ` +
      `console.log(JSON.stringify({jobs: [{name: args[1], state: fs.readFileSync(p, 'utf8')}]})); }\n`,
  };
  for (const [binary, body] of Object.entries(fakes)) {
    fs.writeFileSync(path.join(home, '.local/bin', binary), `#!${process.execPath}\n` +
      `const fs = require('node:fs'); const args = process.argv.slice(2);\n` +
      `fs.appendFileSync(${JSON.stringify(calls)}, JSON.stringify([${JSON.stringify(binary)}, ...args]) + '\\n');\n` + body, {mode: 0o755});
  }
  const runs = () => recorded().filter(call => call[0] === 'mux-job' && call[1] === 'run');
  const recorded = () => fs.existsSync(calls) ? fs.readFileSync(calls, 'utf8').trim().split('\n').map(line => JSON.parse(line)) : [];
  const jiti = createJiti(import.meta.url, {moduleCache: false, fsCache: false});
  // The installed copy, as Pi loads it: the component also installs the shared runner its index.ts imports.
  const installed = path.join(process.env.PI_CODING_AGENT_DIR, 'packages');
  assert.deepEqual(fs.readFileSync(path.join(installed, 'pi-gpu/gpu-job.ts')),
    fs.readFileSync(path.join(repo, 'pi-packages/pi-gpu/gpu-job.ts')));
  const {default: extension, completions} = await jiti.import(path.join(installed, 'pi-gpu/vast/index.ts'));
  const switched = [];
  extension({on: (event, handler) => hooks.set(event, handler),
    registerCommand: (name, definition) => commands.set(name, definition),
    setModel: model => {switched.push(`${model.provider}/${model.id}`);}});
  assert.deepEqual([...commands.keys()], ['vast']);
  assert.ok(completions('up ').some(item => item.value === 'up glm-abl-4xrtx6000d'));
  assert.ok(completions('up deep').some(item => item.value === 'up deepseek-abl-8x3090'));
  assert.ok(completions('offers glm-abl-4x').some(item => item.value === 'offers glm-abl-4xa100'));
  assert.ok(completions('d').some(item => item.value === 'down'));
  assert.equal(completions('unknown').length, 0);
  const ctx = {hasUI: true, ui: {notify: (...v) => notices.push(v), setWidget: (...v) => widgets.push(v),
    confirm: async () => false}, modelRegistry: registry};
  await hooks.get('session_start')({}, ctx);
  assert.deepEqual(widgets, [], 'idle startup must not display a job widget');
  const command = args => commands.get('vast').handler(args, ctx);
  // Declined confirmations and invalid arguments never reach the launcher or mux-job.
  for (const args of ['up glm-abl-4xrtx6000d 55075786 3', 'extend 2', 'down', 'up nope 1 3', 'up glm-abl-4xrtx6000d abc 3',
    'up glm-abl-4xrtx6000d 1 100', 'up glm-abl-4xrtx6000d 1', 'extend', 'offers nope', 'offers nope --fast',
    'offers glm-abl-4xrtx6000d deepseek-abl-8x3090', 'bench /nonexistent/prompt.txt', 'unknown', 'status extra'])
    await command(args);
  assert.deepEqual(recorded(), []);
  assert.equal(fs.existsSync(path.join(home, '.local/state/vast-llm')), false);
  // Read-only commands call the launcher directly.
  await command('status');
  await command('offers glm-abl-4xrtx6000d');
  await command('profiles');
  await command('offers glm-abl-4xrtx6000d --fast');
  await command('offers --fast');
  assert.deepEqual(recorded(), [['vast-llm', 'status'], ['vast-llm', 'offers', 'glm-abl-4xrtx6000d'], ['vast-llm', 'profiles'],
    ['vast-llm', 'offers', 'glm-abl-4xrtx6000d', '--by', 'time'], ['vast-llm', 'offers', '--by', 'time']]);
  // A confirmed rental runs as the mux-job vast-llm (backend pinned) with the explicit deadline and --yes.
  ctx.ui.confirm = async () => true;
  await command('up glm-abl-4xrtx6000d 55075786 3');
  const jobPath = path.join(home, '.local/state/vast-llm/job.json');
  const info = JSON.parse(fs.readFileSync(jobPath, 'utf8'));
  assert.match(info.run, /^vast-llm-\d+-\d+$/);
  assert.deepEqual([info.job, info.backend], ['vast-llm', 'rex']);
  assert.equal(info.served, 'glm-5.3-flash-abl');
  assert.ok(completions('up huihui-nvfp4-1m').some(item => item.value === 'up huihui-nvfp4-1m-1xa100-80'));
  const start = runs()[0];
  assert.deepEqual(start.slice(1, 3), ['run', 'vast-llm']);
  assert.deepEqual(start.slice(start.indexOf('--') + 1, start.indexOf('--') + 3), ['env', '-i']);
  assert.deepEqual(start.slice(-7), [path.join(home, '.local/bin/vast-llm'), 'up', 'glm-abl-4xrtx6000d', '55075786', '--hours', '3', '--yes']);
  // The job's environment snapshot waits for the job (this fake never runs it): private, in a private directory.
  const snapshot = path.join(home, '.local/state/vast-llm/env', info.run);
  assert.ok(start.includes(snapshot));
  assert.equal(fs.statSync(snapshot).mode & 0o777, 0o600);
  assert.equal(fs.statSync(path.dirname(snapshot)).mode & 0o777, 0o700);
  assert.ok(widgets.some(([key, lines]) => key === 'vast' && lines?.[0] === 'vast up glm-abl-4xrtx6000d 55075786 --hours 3 --yes'));
  await command('up glm-abl-4xrtx6000d 55075786 3'); // no second job over an active one
  assert.equal(runs().length, 1);
  // Success: the job ends with exit 0 and Pi switches to the served model.
  fs.writeFileSync(path.join(home, '.local/state/vast-llm/job.log'), '[vast-llm] ready\n[vast-llm] exit 0\n');
  fs.writeFileSync(jobState, 'done');
  await wait(() => !fs.existsSync(jobPath), 'finished job is cleared');
  await wait(() => switched.length === 1, 'switches to the served model');
  assert.deepEqual(switched, ['vast/glm-5.3-flash-abl']);
  // Paid extension and destroy go through the launcher with --yes after confirmation.
  await command('extend 2');
  await command('up glm-abl-4xrtx6000d 55075786 3');
  await command('down'); // stops the running job first, then destroys
  const tail = recorded().slice(-4);
  assert.ok(recorded().some(call => call.join(' ') === 'vast-llm extend 2 --yes'));
  assert.ok(tail.some(call => call.join(' ') === 'mux-job stop vast-llm'));
  assert.deepEqual(fs.readdirSync(path.join(home, '.local/state/vast-llm/env')), [], 'stop removes the unused snapshot');
  assert.deepEqual(tail.at(-1), ['vast-llm', 'down', '--yes']);
  assert.equal(fs.existsSync(jobPath), false);
  assert.deepEqual(widgets.at(-1), ['vast', undefined]);
  // A long-context profile switches Pi to its own served model (the larger window).
  await command('up glm-abl-1m-4xrtx6000d 55075786 2');
  assert.equal(JSON.parse(fs.readFileSync(jobPath, 'utf8')).served, 'glm-5.3-flash-abl-1m');
  await command('down');
  assert.equal(fs.existsSync(jobPath), false);
  // The bench rents nothing: it runs as a job (long prompts take minutes) and its summary is the notice.
  const prompt = path.join(home, 'prompt.txt');
  fs.writeFileSync(prompt, 'long prompt');
  ctx.cwd = home;
  await command('bench prompt.txt');
  const bench = runs().at(-1);
  assert.deepEqual(bench.slice(-3), ['bench', '--prefill', prompt]);
  assert.equal(JSON.parse(fs.readFileSync(jobPath, 'utf8')).served, undefined);
  fs.writeFileSync(path.join(home, '.local/state/vast-llm/job.log'), 'reasoning  PASS\nall tests passed; report: x.json\n[vast-llm] exit 0\n');
  fs.writeFileSync(jobState, 'done');
  await wait(() => !fs.existsSync(jobPath), 'finished bench is cleared');
  assert.deepEqual(notices.at(-1), ['reasoning  PASS\nall tests passed; report: x.json', 'info']);
  assert.equal(switched.length, 1, 'a bench never switches the model');
  await hooks.get('session_shutdown')({}, ctx);
  console.log('Vast Pi SDK/provider and offline extension checks passed');
} finally {
  globalThis.fetch = previousFetch;
  if (previousHome === undefined) delete process.env.HOME; else process.env.HOME = previousHome;
  if (previousAgent === undefined) delete process.env.PI_CODING_AGENT_DIR; else process.env.PI_CODING_AGENT_DIR = previousAgent;
  fs.rmSync(home, {recursive: true, force: true});
}
