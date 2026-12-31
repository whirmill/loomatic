// The OpenAI alias probe of check_pi_runtime.mjs (#644), offline, on the pinned Pi: run again on every Pi pin bump.
// - pi-loomatic-core's pi-aliases.ts loads through Pi's own extension loader (a temporary HOME whose `lane` prints two
//   aliases): both providers are registered, served as the very objects it registered (its session check relies on
//   that), OAuth only; an alias lane whose alias is not declared fails the factory (Pi exits on a load error).
// - Two-turn tool-call replay through the alias's stream wrapper into Pi's real openai-codex transport: the turn-2
//   payload keeps Pi's call_id and item id pairing (the canonical provider takes Pi's CODEX_TOOL_CALL_PROVIDERS path),
//   for the same model and after a model switch; after a switch, the replay under the alias's own provider id
//   flattens them (Pi's foreign-provider path), which is why the wrapper passes the canonical one. No request leaves the machine: the payload is read in
//   onPayload and the fetch refuses.
import assert from 'node:assert/strict';
import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import {pathToFileURL} from 'node:url';

const CANONICAL = 'openai-codex';
const ALIASES = {'openai-codex-luna': CANONICAL, 'openai-codex-team': CANONICAL};

// A JWT-shaped key the transport reads an account from; never a real token.
const fakeKey = () => ['e30', Buffer.from(JSON.stringify({'https://api.openai.com/auth': {chatgpt_account_id: 'probe-account'}})).toString('base64url'), 'sig'].join('.');

function piAi(sdk) {
 for (const dir of [path.join(sdk, '..', 'pi-ai'), path.join(sdk, 'node_modules/@earendil-works/pi-ai')]) {
  if (fs.existsSync(path.join(dir, 'dist/providers/all.js'))) return path.join(dir, 'dist');
 }
 throw new Error('pi-ai not found beside the Pi SDK');
}

// The turn-2 payload of a two-turn tool call: turn 1's assistant message (Pi's stored ids: call_id|item_id) from
// fromModel under provider, its tool result, and a user turn; returns the payload's function call and output items.
async function replay(stream, model, fromModel, provider) {
 const assistant = {role: 'assistant', api: 'openai-codex-responses', provider, model: fromModel, stopReason: 'toolUse', timestamp: 1,
  usage: {input: 0, output: 0, cacheRead: 0, cacheWrite: 0, totalTokens: 0, cost: {input: 0, output: 0, cacheRead: 0, cacheWrite: 0, total: 0}},
  content: [{type: 'toolCall', id: 'call_probe1|fc_probe1', name: 'read', arguments: {path: 'a.txt'}}]};
 const context = {messages: [
  {role: 'system', content: 'probe', timestamp: 0},
  {role: 'user', content: 'read a.txt', timestamp: 0},
  assistant,
  {role: 'toolResult', toolCallId: 'call_probe1|fc_probe1', toolName: 'read', content: [{type: 'text', text: 'hello'}], isError: false, timestamp: 2},
  {role: 'user', content: 'thanks', timestamp: 3},
 ], tools: [{name: 'read', description: 'read a file', parameters: {type: 'object', properties: {path: {type: 'string'}}}}]};
 let payload;
 const result = stream(model, context, {apiKey: fakeKey(), transport: 'sse', reasoning: 'high', cacheRetention: 'none',
  onPayload: (body) => { payload = body; },
  fetch: async () => { throw new Error('probe: network blocked'); }});
 await (result.result ? result.result() : Promise.resolve());
 assert(payload, 'the transport built no payload');
 const items = payload.input ?? [];
 return {call: items.find((item) => item.type === 'function_call'), output: items.find((item) => item.type === 'function_call_output')};
}

export async function probePiAliases({sdk, repo}) {
 const ai = piAi(sdk);
 const all = await import(pathToFileURL(path.join(ai, 'providers/all.js')));
 const models = await import(pathToFileURL(path.join(ai, 'models.js')));
 const lazy = await import(pathToFileURL(path.join(ai, 'api/lazy.js')));
 const aliases = await import(pathToFileURL(path.join(repo, 'pi-packages/pi-loomatic-core/pi-aliases.ts')));
 const runtime = {
  builtin: (id = CANONICAL) => all.builtinProviders().find((provider) => provider.id === id),
  builtinIds: () => all.getBuiltinProviders(),
  clamp: models.clampThinkingLevel,
  errorStream: (model, message, signal) => lazy.lazyStream(model, async () => { throw new Error(message); }, undefined, signal),
 };
 const base = runtime.builtin();
 assert(base, 'Pi has no built-in openai-codex provider');
 for (const alias of Object.keys(ALIASES)) assert(!runtime.builtinIds().includes(alias), `Pi now has a built-in ${alias}`);
 const luna = base.getModels().find((model) => model.id === 'gpt-6-luna');
 const other = base.getModels().find((model) => model.id !== 'gpt-6-luna' && model.api === luna?.api);
 assert(luna && other, 'the openai-codex catalog lacks gpt-6-luna or a second model');

 // Two-turn replay through the wrapper: the canonical provider keeps the pairing.
 const route = {provider: 'openai-codex-luna', canonical: CANONICAL, model: 'gpt-6-luna', effort: 'high', maxEffort: 'high'};
 const provider = aliases.aliasProvider('openai-codex-luna', base, runtime, {route, attempts: new aliases.Attempts(), refuse: () => {}});
 const aliasModel = provider.getModels().find((model) => model.id === 'gpt-6-luna');
 const same = await replay(provider.streamSimple, aliasModel, 'gpt-6-luna', CANONICAL);
 assert.equal(same.call?.call_id, 'call_probe1', 'same model: the function call keeps its call_id');
 assert.equal(same.call?.id, 'fc_probe1', 'same model: the function call keeps its item id');
 assert.equal(same.output?.call_id, 'call_probe1', 'same model: the output answers that call_id');
 const switched = await replay(provider.streamSimple, aliasModel, other.id, CANONICAL);
 assert(switched.call && switched.output && switched.call.call_id === switched.output.call_id, 'after a model switch: call and output stay paired');
 // The reason for the canonical provider: under the alias's own id, a replay after a model switch takes Pi's
 // foreign-provider path and flattens the stored ids (a same-model replay keeps them either way).
 const raw = await replay(base.streamSimple, aliasModel, other.id, 'openai-codex-luna');
 assert.notEqual(raw.call?.call_id, 'call_probe1', 'under the alias id Pi keeps the ids after a switch: the canonical provider is no longer needed (review the wrapper)');

 // The owner's openai OAuth route (#644): Pi's built-in openai takes an API key and an OAuth sign-in, both against the
 // Responses API; the lane's clone keeps the OAuth one alone and sends nothing on an API key.
 const openai = runtime.builtin('openai');
 assert(openai?.auth?.apiKey && openai?.auth?.oauth, "Pi's openai no longer has both an API key and an OAuth sign-in: review the OAuth route");
 const sol = openai.getModels().find((model) => model.api === 'openai-responses');
 assert(sol, "Pi's openai has no Responses API model");
 const oauthRoute = {provider: 'openai', canonical: 'openai', model: sol.id, effort: undefined, maxEffort: 'high'};
 const clone = aliases.aliasProvider('openai', openai, runtime, {route: oauthRoute, attempts: new aliases.Attempts(), refuse: () => {}});
 assert.equal(clone.auth.apiKey, undefined, 'the openai clone is OAuth only');
 const keyed = clone.streamSimple(clone.getModels().find((model) => model.id === sol.id), {messages: []}, {apiKey: 'sk-probe', reasoning: 'off'});
 const keyedResult = await keyed.result();
 assert.match(String(keyedResult.errorMessage), /carries an API key/, 'an API key is refused before any request');

 // The extension through Pi's own loader, in a temporary HOME whose lane prints the aliases.
 const {DefaultResourceLoader, SettingsManager, ModelRuntime, SessionManager, createAgentSession} = await import(pathToFileURL(path.join(sdk, 'dist/index.js')));
 const temp = fs.mkdtempSync(path.join(os.tmpdir(), 'pi-aliases-probe-'));
 const checked = {};
 const lanes = ['LOOMATIC_LANE', 'LOOMATIC_LANE_GENERATION', 'LOOMATIC_LANE_PI_ROUTE', 'DOTFILES_LANE', 'XDG_STATE_HOME', 'OPENAI_API_KEY'];
 const kept = Object.fromEntries(['HOME', 'PI_CODING_AGENT_DIR', ...lanes].map((key) => [key, process.env[key]]));
 try {
  fs.mkdirSync(path.join(temp, '.local/bin'), {recursive: true});
  fs.mkdirSync(path.join(temp, 'agent'), {recursive: true});
  fs.writeFileSync(path.join(temp, '.local/bin/lane'), `#!/bin/sh\necho '${JSON.stringify(ALIASES)}'\n`, {mode: 0o755});
  fs.writeFileSync(path.join(temp, 'agent/settings.json'), '{}');
  process.env.HOME = temp;
  process.env.PI_CODING_AGENT_DIR = path.join(temp, 'agent');
  for (const key of lanes) delete process.env[key]; // a root session, even when the probe runs inside a lane
  const load = async () => {
   const settingsManager = SettingsManager.inMemory({}, {projectTrusted: false});
   const loader = new DefaultResourceLoader({cwd: temp, agentDir: path.join(temp, 'agent'), settingsManager, noThemes: true,
    additionalExtensionPaths: [path.join(repo, 'pi-packages/pi-loomatic-core/pi-aliases.ts')]});
   await loader.reload({projectTrusted: false});
   return {loader, settingsManager};
  };
  const {loader, settingsManager} = await load();
  assert.deepEqual(loader.getExtensions().errors, [], 'pi-aliases.ts loads in a root session');
  const modelRuntime = await ModelRuntime.create({modelsPath: path.join(temp, 'agent/models.json'), allowModelNetwork: false, refreshOnCreate: false});
  const {session} = await createAgentSession({cwd: temp, agentDir: path.join(temp, 'agent'), modelRuntime, settingsManager,
   sessionManager: SessionManager.inMemory(temp), resourceLoader: loader});
  try {
   for (const alias of Object.keys(ALIASES)) {
    const registered = modelRuntime.getProvider(alias);
    assert(registered && aliases.isAliasProvider(registered, alias), `${alias} is served as the provider pi-aliases.ts registered`);
    assert.equal(registered.auth.apiKey, undefined, `${alias}: OAuth only`);
    assert(modelRuntime.getModel(alias, 'gpt-6-luna'), `${alias}/gpt-6-luna resolves`);
   }
  } finally { session.dispose(); }
  // An opted-in openai OAuth lane through Pi's own loader (PR #661 review N6): its openai is the extension's OAuth-only
  // clone, no alias is served there, and an API key in the environment is gone before the session starts.
  fs.mkdirSync(path.join(temp, 'state/lane/probe-lane/.meta'), {recursive: true});
  fs.writeFileSync(path.join(temp, 'state/lane/probe-lane/.meta/lane.json'), JSON.stringify({kind: 'pi', generation: 'g1'}));
  fs.writeFileSync(path.join(temp, 'agent/auth.json'), JSON.stringify({openai: {type: 'oauth'}}), {mode: 0o600});
  Object.assign(process.env, {LOOMATIC_LANE: 'probe-lane', LOOMATIC_LANE_GENERATION: 'g1', XDG_STATE_HOME: path.join(temp, 'state'),
   OPENAI_API_KEY: 'sk-probe-not-a-key', LOOMATIC_LANE_PI_ROUTE: JSON.stringify({provider: 'openai', canonical: 'openai', model: sol.id,
    effort: null, max_effort: 'high'})});
  const oauthLane = await load();
  assert.deepEqual(oauthLane.loader.getExtensions().errors, [], 'pi-aliases.ts loads in an opted-in openai lane');
  assert.equal(process.env.OPENAI_API_KEY, undefined, 'the API key is dropped');
  const laneRuntime = await ModelRuntime.create({modelsPath: path.join(temp, 'agent/models.json'), allowModelNetwork: false, refreshOnCreate: false});
  const failure = path.join(temp, 'state/lane/probe-lane/.meta/pi-failure.json');
  // The session on the admitted route; bindExtensions emits session_start, which the extension checks (PR #661
  // re-review N2): the admitted model and a thinking level within max_effort pass, a level above it shuts down.
  const laneSession = async (thinkingLevel) => {
   const runtime = await ModelRuntime.create({modelsPath: path.join(temp, 'agent/models.json'), allowModelNetwork: false, refreshOnCreate: false});
   const {session} = await createAgentSession({cwd: temp, agentDir: path.join(temp, 'agent'), modelRuntime: runtime,
    settingsManager: oauthLane.settingsManager, sessionManager: SessionManager.inMemory(temp), resourceLoader: oauthLane.loader,
    model: runtime.getModel('openai', sol.id), thinkingLevel});
   let shut = 0;
   await session.bindExtensions({shutdownHandler: () => { shut++; }});
   return {runtime, session, shut: () => shut};
  };
  const passing = await laneSession('high');
  try {
   const served = passing.runtime.getProvider('openai');
   assert(served && aliases.isAliasProvider(served, 'openai'), "the lane's openai is the provider pi-aliases.ts registered");
   assert.equal(served.auth.apiKey, undefined, "the lane's openai is OAuth only");
   for (const alias of Object.keys(ALIASES)) assert.equal(passing.runtime.getProvider(alias), undefined, `${alias} is not served in an openai lane`);
   assert.equal(passing.shut(), 0, 'session_start admits the session on its admitted route');
   assert(!fs.existsSync(failure), 'no failure record for an admitted session');
  } finally { passing.session.dispose(); }
  // A route with an exact effort and a session at another level: session_start shuts it down and writes the lane's
  // configuration record.
  process.env.LOOMATIC_LANE_PI_ROUTE = JSON.stringify({provider: 'openai', canonical: 'openai', model: sol.id, effort: 'high', max_effort: 'high'});
  fs.writeFileSync(path.join(temp, 'agent/auth.json'), JSON.stringify({openai: {type: 'oauth'}}), {mode: 0o600});
  const exact = await load();
  const mismatched = await (async () => {
   const runtime = await ModelRuntime.create({modelsPath: path.join(temp, 'agent/models.json'), allowModelNetwork: false, refreshOnCreate: false});
   const {session} = await createAgentSession({cwd: temp, agentDir: path.join(temp, 'agent'), modelRuntime: runtime,
    settingsManager: exact.settingsManager, sessionManager: SessionManager.inMemory(temp), resourceLoader: exact.loader,
    model: runtime.getModel('openai', sol.id), thinkingLevel: 'low'});
   let shut = 0;
   await session.bindExtensions({shutdownHandler: () => { shut++; }});
   return {session, shut: () => shut};
  })();
  try {
   assert.equal(mismatched.session.thinkingLevel, 'low', 'the session runs at low');
   assert.equal(mismatched.shut(), 1, 'session_start shuts a session off its admitted effort down');
   assert.equal(JSON.parse(fs.readFileSync(failure, 'utf8')).class, 'configuration', 'its configuration record is written');
  } finally { mismatched.session.dispose(); fs.rmSync(failure, {force: true}); }
  checked.sessionStart = 'admitted and refused';
  fs.rmSync(path.join(temp, 'agent/auth.json'));
  // A lane off a subscription route: its built-in openai-codex is served instrumented for evidence only (same auth and
  // models), and no alias (PR #661 re-review N2).
  delete process.env.LOOMATIC_LANE_PI_ROUTE;
  delete process.env.OPENAI_API_KEY;
  const plainLane = await load();
  assert.deepEqual(plainLane.loader.getExtensions().errors, [], 'pi-aliases.ts loads in a lane off a subscription route');
  const plainRuntime = await ModelRuntime.create({modelsPath: path.join(temp, 'agent/models.json'), allowModelNetwork: false, refreshOnCreate: false});
  const plainSession = (await createAgentSession({cwd: temp, agentDir: path.join(temp, 'agent'), modelRuntime: plainRuntime,
   settingsManager: plainLane.settingsManager, sessionManager: SessionManager.inMemory(temp), resourceLoader: plainLane.loader})).session;
  try {
   const codex = plainRuntime.getProvider(CANONICAL);
   assert(codex && aliases.isEvidenceProvider(codex, CANONICAL), "the lane's openai-codex is served instrumented for evidence");
   assert.deepEqual(Object.keys(codex.auth).sort(), Object.keys(base.auth).sort(), 'its auth is the built-in one');
   assert.deepEqual(codex.getModels().map((model) => model.id), base.getModels().map((model) => model.id), 'its models are the built-in ones');
   for (const alias of Object.keys(ALIASES)) assert.equal(plainRuntime.getProvider(alias), undefined, `${alias} is not served off a subscription route`);
  } finally { plainSession.dispose(); }
  for (const key of lanes) delete process.env[key];
  process.env.LOOMATIC_LANE_PI_ROUTE = JSON.stringify({provider: 'openai-codex-gone', canonical: CANONICAL, model: 'gpt-6-luna', effort: 'high', max_effort: 'high'});
  const refused = await load();
  const errors = refused.loader.getExtensions().errors.map((item) => item.error).join('\n');
  assert.match(errors, /subscription route refused: alias openai-codex-gone is not declared/, 'an undeclared alias fails the factory (Pi exits 1 on it)');
 } finally {
  for (const [key, value] of Object.entries(kept)) {
   if (value === undefined) delete process.env[key];
   else process.env[key] = value;
  }
  fs.rmSync(temp, {recursive: true, force: true});
 }
 return {aliases: Object.keys(ALIASES), sameModelCallId: same.call.call_id, switchedPaired: true, rawCallId: raw.call?.call_id ?? null, ...checked};
}
