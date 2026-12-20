#!/usr/bin/env node
// Installed Pi SDK validation of the GPU kits' /gpu command, one temporary one-kit HOME per kit (vast-llm, colab-llm,
// azure-llm): each installs alone, Pi's loader on its settings loads only /gpu (and Colab's /candor), the models
// registry reads its provider, and /gpu offers exactly its provider. No auth, sockets, network, provider calls or
// rentals: the launchers, loomux, loomux-job (and their former names mux, mux-job, never run), Colab CLI and ssh are fakes that
// record their arguments, on a PATH without the real home's ~/.local/bin (no real loomux is ever reached).
// Merges check_vast_llm.mjs and check_colab_llm.mjs (#227). Since #309 each kit builds its Go commands (loomgpu since
// #334: its provider command /gpu runs, the launchers' helpers; the kit's former names no longer linked) from this checkout: with the real user's pinned Go and module cache,
// used read-only (offline builds, a build cache of the check's own), never the real home's installed commands.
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
const {ReadOnlyAuthStorage} = await import(pathToFileURL(path.join(sdkPath, 'dist/core/auth-storage.js')));
const saved = Object.fromEntries(['HOME', 'PATH', 'PI_CODING_AGENT_DIR', 'COLAB_BIN', 'COLAB_LLM_SESSION'].map(key => [key, process.env[key]]));
// The kits run loomux and loomux-job from ${HOME}/.local/bin, then PATH: each kit's PATH is this
// one, without the real home's ~/.local/bin, and none of its directories may hold one of those names, so a missing
// fake fails here instead of reaching the real multiplexer.
const MUX_NAMES = ['loomux', 'loomux-job', 'mux', 'mux-job'];
const kitPath = (process.env.PATH ?? '').split(path.delimiter)
  .filter(dir => dir && path.resolve(dir) !== path.join(os.homedir(), '.local/bin')).join(path.delimiter);
for (const dir of kitPath.split(path.delimiter)) for (const name of MUX_NAMES)
  assert.ok(!fs.existsSync(path.join(dir, name)), `${path.join(dir, name)} is on PATH: the check would reach it instead of its fakes`);
// The real user's pinned Go (installer/mise.toml's, under mise's installs as the installer finds them: MISE_DATA_DIR,
// else XDG_DATA_HOME's or ~/.local/share's mise) and module cache (as Go finds it: GOMODCACHE, else pkg/mod under
// GOPATH's first entry or ~/go), read before any HOME changes. Without them, an error naming the explicit install.
const EXPLICIT_INSTALL = 'installer/sync install --yes --components vast-llm';
const userGo = (() => {
  const home = os.homedir();
  const version = /^go = "([^"]+)"$/m.exec(fs.readFileSync(path.join(repo, 'installer/mise.toml'), 'utf8'))?.[1];
  assert.ok(version, 'installer/mise.toml pins no go');
  const miseData = process.env.MISE_DATA_DIR || path.join(process.env.XDG_DATA_HOME || path.join(home, '.local/share'), 'mise');
  const go = path.join(miseData, 'installs/go', version, 'bin/go');
  const gopath = (process.env.GOPATH ?? '').split(path.delimiter)[0];
  const modCache = process.env.GOMODCACHE || (gopath ? path.join(gopath, 'pkg/mod') : path.join(home, 'go/pkg/mod'));
  const usable = (() => { try { fs.accessSync(go, fs.constants.X_OK); return fs.statSync(go).isFile(); } catch { return false; } })();
  if (!usable) throw new Error(`The pinned Go ${version} is not at ${go}: run ${EXPLICIT_INSTALL} from the checkout once`);
  if (!path.isAbsolute(modCache) || !fs.statSync(modCache, {throwIfNoEntry: false})?.isDirectory())
    throw new Error(`No Go module cache at ${modCache}: run ${EXPLICIT_INSTALL} from the checkout once`);
  return {version, go, modCache};
})();
// One build cache for the check's homes (the commands build once), removed at the end.
const goCache = fs.realpathSync(fs.mkdtempSync(path.join(os.tmpdir(), 'gpu-kits-go-cache-')));
const previousFetch = globalThis.fetch;
// The live intervals (a /gpu job's poll is one): every check ends its session, so none outlives the home it watched.
const {setInterval: realSetInterval, clearInterval: realClearInterval} = globalThis;
const intervals = new Set();
globalThis.setInterval = (...args) => { const id = realSetInterval(...args); intervals.add(id); return id; };
globalThis.clearInterval = id => { intervals.delete(id); return realClearInterval(id); };
const noPoll = kit => assert.equal(intervals.size, 0, `/gpu ${kit}: a job poll outlived its check and home`);
const wait = async (condition, label) => {
  for (let i = 0; i < 300 && !condition(); i++) await new Promise(resolve => setTimeout(resolve, 10));
  assert.ok(condition(), label);
};

/** A one-kit home: COMPONENT installed alone, its extension loaded by Pi's loader and imported as Pi loads it. */
async function oneKitHome(component, provider, env, fakes) {
  const home = fs.realpathSync(fs.mkdtempSync(path.join(os.tmpdir(), `${component}-ui-`)));
  process.env.HOME = home;
  process.env.PATH = kitPath;
  process.env.PI_CODING_AGENT_DIR = path.join(home, 'custom-agent');
  for (const [key, value] of Object.entries(env)) process.env[key] = typeof value === 'function' ? value(home) : value;
  // The installer finds a --home's pinned Go under that home's mise installs: there, a link to the user's.
  const pinned = path.join(home, '.local/share/mise/installs/go', userGo.version, 'bin/go');
  fs.mkdirSync(path.dirname(pinned), {recursive: true});
  fs.symlinkSync(userGo.go, pinned);
  const goEnv = Object.fromEntries(Object.entries(process.env).filter(([key]) => !key.startsWith('GO') && !key.startsWith('CGO_')));
  try {
    execFileSync(path.join(repo, 'installer/sync'), ['install', '--yes', '--home', home, '--packages', component,
      '--dependencies', 'none', '--skip-dependency-install'], {env: {...goEnv, UV_PYTHON_DOWNLOADS: 'never',
      GOMODCACHE: userGo.modCache, GOCACHE: goCache}, stdio: ['ignore', 'pipe', 'pipe']});
  } catch (error) {
    throw new Error(`${component} did not install with its Go commands built from the checkout (a module go.sum pins missing ` +
      `from ${userGo.modCache}?): run ${EXPLICIT_INSTALL} from the checkout once\n${error.stdout ?? ''}${error.stderr ?? error.message}`);
  }
  // Its Go binary is built from this checkout into the home (not the real home's): loomgpu, whose provider command /gpu
  // runs; the former names the kits linked to it until v0.3.0 are no longer installed (#334).
  assert.ok(fs.lstatSync(path.join(home, '.local/bin/loomgpu')).isFile() &&
    fs.statSync(path.join(home, '.local/bin/loomgpu')).mode & 0o111, `${component}: loomgpu not built`);
  for (const command of ['gpu-provider', 'gpu-helper', 'gpu-eval'])
    assert.ok(!fs.lstatSync(path.join(home, '.local/bin', command), {throwIfNoEntry: false}), `${component}: ${command} installed`);
  const agent = process.env.PI_CODING_AGENT_DIR;
  const settings = JSON.parse(fs.readFileSync(path.join(agent, 'settings.json'), 'utf8'));
  // Installing the component enables the one extension: Pi's loader, on these settings, loads only /gpu (and the
  // provider's prompt command, Colab's /candor).
  assert.deepEqual(settings.packages.filter(p => (p.source ?? p) === './packages/pi-gpu'),
    [{source: './packages/pi-gpu', extensions: ['index.ts']}]);
  const loader = new sdk.DefaultResourceLoader({cwd: home, agentDir: agent, noSkills: true, noThemes: true,
    settingsManager: sdk.SettingsManager.inMemory({packages: settings.packages}, {projectTrusted: false})});
  loader.packageManager.installParsedSource = async () => {throw new Error('No installs');};
  await loader.reload({projectTrusted: false});
  assert.deepEqual(loader.getExtensions().errors, []);
  const loaded = loader.getExtensions().extensions.flatMap(e => [...e.commands.keys()]).sort();
  assert.deepEqual(loaded, provider === 'colab' ? ['candor', 'gpu'] : ['gpu']);
  const runtime = await sdk.ModelRuntime.create({
    credentials: new ReadOnlyAuthStorage(path.join(home, 'absent-auth.json')),
    modelsPath: path.join(agent, 'models.json'), allowModelNetwork: false, refreshOnCreate: false,
    modelsStore: {read: async () => undefined, write: async () => {throw new Error('Cache write forbidden');},
      delete: async () => {throw new Error('Cache delete forbidden');}},
  });
  await runtime.refresh({allowNetwork: false});
  const registry = new sdk.ModelRegistry(runtime);
  assert.equal(registry.getError(), undefined);
  const calls = path.join(home, 'fake-calls.jsonl');
  // Each multiplexer fake under its loomux name and its former one (#310), each recording its own name (the former ones
  // to show they are never run): a job call names its backend (LOOMUX_BACKEND).
  const named = Object.entries(fakes(home)).flatMap(([binary, body]) =>
    binary === 'mux' || binary === 'mux-job' ? [[`loo${binary}`, body], [binary, body]] : [[binary, body]]);
  for (const [binary, body] of named) {
    const name = binary.endsWith('mux-job') ? `${binary}@\${process.env.LOOMUX_BACKEND ?? ''}` : binary;
    fs.writeFileSync(path.join(home, '.local/bin', binary), `#!${process.execPath}\n` +
      `const fs = require('node:fs'); const args = process.argv.slice(2);\n` +
      `fs.appendFileSync(${JSON.stringify(calls)}, JSON.stringify([\`${name}\`, ...args]) + '\\n');\n` + body, {mode: 0o755});
  }
  const recorded = () => fs.existsSync(calls) ? fs.readFileSync(calls, 'utf8').trim().split('\n').map(line => JSON.parse(line)) : [];
  // The installed copy, as Pi loads it: the component also installs the runner its index.ts imports.
  const installed = path.join(agent, 'packages/pi-gpu');
  assert.deepEqual(fs.readFileSync(path.join(installed, 'gpu-job.ts')), fs.readFileSync(path.join(repo, 'pi-packages/pi-gpu/gpu-job.ts')));
  const jiti = createJiti(import.meta.url, {moduleCache: false, fsCache: false});
  const {default: extension, completions} = await jiti.import(path.join(installed, 'index.ts'));
  const hooks = new Map();
  const commands = new Map();
  const switched = [];
  extension({on: (event, handler) => hooks.set(event, handler), registerCommand: (name, definition) => commands.set(name, definition),
    setModel: model => {switched.push(`${model.provider}/${model.id}`);}});
  // A one-kit home offers exactly its provider.
  assert.deepEqual(completions('').map(item => item.value), [provider]);
  assert.equal(commands.get('gpu').getArgumentCompletions, completions);
  const notices = [];
  const widgets = [];
  const statuses = [];
  const ctx = {hasUI: true, cwd: home, ui: {notify: (...v) => notices.push(v), setWidget: (...v) => widgets.push(v),
    setStatus: (...v) => statuses.push(v), confirm: async () => false, editor: async () => undefined}, modelRegistry: registry};
  const command = args => commands.get('gpu').handler(`${provider} ${args}`, ctx);
  return {home, registry, completions, hooks, commands, switched, notices, widgets, statuses, ctx, command, recorded, installed};
}

const muxJobFake = (jobState, failStop = '') => `const p=${JSON.stringify(jobState)}; if(args[0]==='run') fs.writeFileSync(p, 'running'); ` +
  `if(args[0]==='stop') { if(${JSON.stringify(failStop)} && fs.existsSync(${JSON.stringify(failStop)})) process.exit(1); fs.writeFileSync(p, 'stopped'); } ` +
  `if(args[0]==='status') { if(!fs.existsSync(p)) {console.error('loomux-job status: no job named ' + args[1]); process.exit(1);} ` +
  `console.log(JSON.stringify({jobs: [{name: args[1], state: fs.readFileSync(p, 'utf8')}]})); }\n`;

async function checkVast() {
  const kit = await oneKitHome('vast-llm', 'vast', {VAST_LLM_PORT: '18081'}, home => ({
    'vast-llm': `console.log('[vast-llm] fake ' + args.join(' '));\n`,
    mux: `console.log(JSON.stringify({backend: 'rex'}));\n`,
    'mux-job': muxJobFake(path.join(home, 'fake-mux-job-state')),
  }));
  const {home, registry, completions, hooks, switched, notices, widgets, ctx, command} = kit;
  const jobState = path.join(home, 'fake-mux-job-state');
  try {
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
    const recorded = kit.recorded;
    const runs = () => recorded().filter(call => call[0].startsWith('loomux-job') && call[1] === 'run');
    assert.ok(completions('vast up ').some(item => item.value === 'vast up glm-abl-4xrtx6000d'));
    assert.ok(completions('vast up deep').some(item => item.value === 'vast up deepseek-abl-8x3090'));
    assert.ok(completions('vast offers glm-abl-4x').some(item => item.value === 'vast offers glm-abl-4xa100'));
    assert.ok(completions('vast d').some(item => item.value === 'vast down'));
    assert.equal(completions('vast unknown').length, 0);
    assert.equal(completions('colab ').length, 0, 'a one-kit home offers no other provider');
    await hooks.get('session_start')({}, ctx);
    assert.deepEqual(widgets, [], 'idle startup must not display a job widget');
    // Declined confirmations and invalid arguments never reach the launcher or loomux-job; another provider is refused.
    for (const args of ['up glm-abl-4xrtx6000d 55075786 3', 'extend 2', 'down', 'up nope 1 3', 'up glm-abl-4xrtx6000d abc 3',
      'up glm-abl-4xrtx6000d 1 100', 'up glm-abl-4xrtx6000d 1', 'extend', 'offers nope', 'offers nope --fast',
      'offers glm-abl-4xrtx6000d deepseek-abl-8x3090', 'bench /nonexistent/prompt.txt', 'unknown', 'status extra'])
      await command(args);
    await kit.commands.get('gpu').handler('colab up test-t4', ctx);
    assert.match(notices.at(-1)[0], /^Usage: \/gpu <vast> \[command\]/);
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
    // A confirmed rental runs as the loomux-job vast-llm (backend pinned) with the explicit deadline and --yes.
    ctx.ui.confirm = async () => true;
    await command('up glm-abl-4xrtx6000d 55075786 3');
    const jobPath = path.join(home, '.local/state/vast-llm/job.json');
    const info = JSON.parse(fs.readFileSync(jobPath, 'utf8'));
    assert.match(info.run, /^vast-llm-\d+-\d+$/);
    assert.deepEqual([info.job, info.backend], ['vast-llm', 'rex']);
    assert.equal(info.served, 'glm-5.3-flash-abl');
    assert.ok(completions('vast up huihui-nvfp4-1m').some(item => item.value === 'vast up huihui-nvfp4-1m-1xa100-80'));
    const start = runs()[0];
    assert.deepEqual(start.slice(0, 3), ['loomux-job@rex', 'run', 'vast-llm']);
    assert.deepEqual(start.slice(start.indexOf('--') + 1, start.indexOf('--') + 3), ['env', '-i']);
    assert.ok(start.includes('gpu vast-job'), 'the job hint names /gpu vast log');
    assert.deepEqual(start.slice(-7), [path.join(home, '.local/bin/vast-llm'), 'up', 'glm-abl-4xrtx6000d', '55075786', '--hours', '3', '--yes']);
    // The job's environment snapshot waits for the job (this fake never runs it): private, in a private directory.
    const snapshot = path.join(home, '.local/state/vast-llm/env', info.run);
    assert.ok(start.includes(snapshot));
    assert.equal(fs.statSync(snapshot).mode & 0o777, 0o600);
    assert.equal(fs.statSync(path.dirname(snapshot)).mode & 0o777, 0o700);
    assert.ok(widgets.some(([key, lines]) => key === 'vast' && lines?.[0] === 'vast up glm-abl-4xrtx6000d 55075786 --hours 3 --yes'));
    await command('up glm-abl-4xrtx6000d 55075786 3'); // no second job over an active one
    assert.equal(runs().length, 1);
    assert.deepEqual(notices.at(-1), ['Job running: /gpu vast log or /gpu vast down', 'warning']);
    // Success: the job ends with exit 0 and Pi switches to the served model.
    fs.writeFileSync(path.join(home, '.local/state/vast-llm/job.log'), '[vast-llm] ready\n[vast-llm] exit 0\n');
    fs.writeFileSync(jobState, 'done');
    await wait(() => !fs.existsSync(jobPath), 'finished job is cleared');
    await wait(() => switched.length === 1, 'switches to the served model');
    assert.deepEqual(switched, ['vast/glm-5.3-flash-abl']);
    assert.ok(notices.some(([message, level]) => message === 'vast up: ready' && level === 'info'));
    // Paid extension and destroy go through the launcher with --yes after confirmation.
    await command('extend 2');
    await command('up glm-abl-4xrtx6000d 55075786 3');
    await command('down'); // stops the running job first, then destroys
    const tail = recorded().slice(-4);
    assert.ok(recorded().some(call => call.join(' ') === 'vast-llm extend 2 --yes'));
    assert.ok(tail.some(call => call.join(' ') === 'loomux-job@rex stop vast-llm'));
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
    // Every multiplexer call so far was loomux's; where only the former names are installed, the kit asks neither
    // (#310's compatibility release was v0.2.0): loomux is not installed.
    assert.ok(!recorded().some(call => call[0] === 'mux' || call[0].startsWith('mux-job')), 'a former name used beside loomux');
    fs.rmSync(path.join(home, '.local/bin/loomux'));
    fs.rmSync(path.join(home, '.local/bin/loomux-job'));
    const before = recorded().length;
    const {muxBackend} = await createJiti(import.meta.url, {moduleCache: false, fsCache: false}).import(path.join(kit.installed, 'gpu-job.ts'));
    await assert.rejects(muxBackend(), /loomux is not installed/);
    assert.equal(recorded().length, before, 'a former name was run');
  } finally {
    fs.rmSync(home, {recursive: true, force: true});
  }
}

async function checkColab() {
  const kit = await oneKitHome('colab-llm', 'colab', {COLAB_LLM_PORT: '18000', COLAB_LLM_SESSION: 'llm',
    COLAB_BIN: home => path.join(home, '.local/bin/colab')}, home => ({
    mux: `console.log(JSON.stringify({backend: 'herdr'}));\n`,
    'mux-job': muxJobFake(path.join(home, 'fake-mux-job-state'), path.join(home, 'fake-mux-job-stop-fails')),
    colab: 'console.log("fake stop requested");\n',
    ssh: 'process.exit(7);\n',
  }));
  const {home, registry, completions, hooks, commands, notices, widgets, statuses, ctx, command, recorded} = kit;
  const failStop = path.join(home, 'fake-mux-job-stop-fails');
  try {
    const models = registry.getAll().filter(model => model.provider === 'colab');
    assert.equal(models.length, 4);
    assert.ok(models.every(model => model.baseUrl === 'http://127.0.0.1:18000/v1'));
    assert.equal(registry.getAvailable().filter(model => model.provider === 'colab').length, 4);
    assert.deepEqual([...commands.keys()], ['gpu', 'candor']);
    assert.ok(completions('colab up ').some(item => item.value === 'colab up test-t4'));
    assert.ok(completions('colab start ').some(item => item.value === 'colab start G4'));
    assert.equal(completions('colab unknown').length, 0);
    await hooks.get('session_start')({}, ctx);
    assert.deepEqual(statuses, [], 'idle startup must not register a persistent footer hint');
    assert.deepEqual(widgets, [], 'idle startup must not display a job widget');
    assert.equal(fs.existsSync(path.join(home, '.local/state/colab-llm')), false);
    await command('up test-t4'); // declined confirmation must not spawn anything
    await command('start A100');
    await command('status');
    await command('up unknown');
    await command('unknown');
    assert.equal(fs.existsSync(path.join(home, '.local/state/colab-llm')), false);
    assert.equal(kit.switched.length, 0);
    assert.deepEqual(recorded(), []);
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
    const calls = recorded();
    const starts = calls.filter(call => call[0].startsWith('loomux-job@') && call[1] === 'run');
    assert.equal(starts.length, 1);
    assert.deepEqual(starts[0].slice(0, 3), ['loomux-job@herdr', 'run', 'colab-llm']);
    assert.deepEqual(starts[0].slice(-3), [path.join(home, '.local/bin/colab-llm'), 'up', 'test-t4']);
    // Every later loomux-job call names the job and stays on the backend it started on, the launcher's stop included.
    assert.ok(calls.filter(call => call[0].startsWith('loomux-job')).every(call => call[0] === 'loomux-job@herdr' && call[2] === 'colab-llm'));
    assert.ok(calls.some(call => call.join(' ') === 'loomux-job@herdr stop colab-llm'));
    assert.deepEqual(calls.filter(call => call[0] === 'colab'), [['colab', 'stop', '-s', 'llm']]);
    assert.equal(kit.switched.length, 0);
    await command('up test-t4');
    const survivingJob = JSON.parse(fs.readFileSync(jobPath, 'utf8'));
    fs.writeFileSync(failStop, 'simulate cancellation failure');
    await command('stop');
    assert.equal(fs.existsSync(jobPath), true, 'retain the cleanup handle after failed cancellation');
    assert.equal(fs.existsSync(path.join(home, '.local/state/colab-llm', `cancel-${survivingJob.run}`)), true);
    assert.ok(notices.some(([message]) => message.includes('Local deletion not confirmed')));
    assert.equal(recorded().filter(call => call[0] === 'colab' && call[1] === 'stop').length, 2, 'remote stop still attempted');
    fs.rmSync(failStop);
    await command('down'); // the alias of stop
    assert.equal(fs.existsSync(jobPath), false);
    // A stale successful job from an earlier Pi must not switch away from the current model.
    fs.writeFileSync(jobPath, JSON.stringify({...survivingJob, command: 'up', args: ['up', 'test-t4']}));
    fs.writeFileSync(path.join(home, '.local/state/colab-llm/job-llm.log'), '[colab-llm] exit 0\n');
    await hooks.get('session_start')({}, ctx);
    assert.deepEqual(statuses, [], 'reattaching a job must not restore the static footer hint');
    await wait(() => !fs.existsSync(jobPath), 'the reattached job is cleared');
    assert.equal(kit.switched.length, 0, 'stale reattached completion must not select an unverified model');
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
  } finally {
    fs.rmSync(home, {recursive: true, force: true});
  }
}

async function checkAzure() {
  const kit = await oneKitHome('azure-llm', 'azure', {AZURE_LLM_PORT: '18082'}, home => ({
    'azure-llm': `console.log('[azure-llm] fake ' + args.join(' '));\n`,
    mux: `console.log(JSON.stringify({backend: 'rex'}));\n`,
    'mux-job': muxJobFake(path.join(home, 'fake-mux-job-state')),
  }));
  const {home, registry, completions, hooks, ctx, command, recorded} = kit;
  try {
    assert.ok(registry.getAll().some(model => model.provider === 'azure' && model.baseUrl === 'http://127.0.0.1:18082/v1'));
    assert.ok(completions('azure q').some(item => item.value === 'azure quota'));
    // Over the provider's 23-hour cap, or declined: nothing runs.
    await command('up qwen4-heretic-q8-1m-pro6000 24');
    await command('up qwen4-heretic-q8-1m-pro6000 2');
    assert.deepEqual(recorded(), []);
    ctx.ui.confirm = async () => true;
    await command('up qwen4-heretic-q8-1m-pro6000 2 --on-demand');
    const run = recorded().find(call => call[1] === 'run');
    assert.deepEqual(run.slice(-7), [path.join(home, '.local/bin/azure-llm'), 'up', 'qwen4-heretic-q8-1m-pro6000', '--hours', '2', '--on-demand', '--yes']);
    // down stops the running job, then runs as the job itself (Azure takes minutes to delete the group).
    await command('down');
    assert.ok(recorded().some(call => call.join(' ') === 'loomux-job@rex stop azure-llm'));
    assert.deepEqual(recorded().filter(call => call[1] === 'run').at(-1).slice(-2), ['down', '--yes']);
    await hooks.get('session_shutdown')({}, ctx); // stops the down job's poll before the home goes
  } finally {
    fs.rmSync(home, {recursive: true, force: true});
  }
}

try {
  globalThis.fetch = () => {throw new Error('Network forbidden in the GPU kits check');};
  await checkVast();
  noPoll('vast');
  await checkColab();
  noPoll('colab');
  await checkAzure();
  noPoll('azure');
  console.log('GPU kits Pi SDK/provider and offline /gpu checks passed (vast, colab, azure; one kit per home)');
} finally {
  fs.rmSync(goCache, {recursive: true, force: true});
  globalThis.fetch = previousFetch;
  Object.assign(globalThis, {setInterval: realSetInterval, clearInterval: realClearInterval});
  for (const [key, value] of Object.entries(saved)) if (value === undefined) delete process.env[key]; else process.env[key] = value;
}
