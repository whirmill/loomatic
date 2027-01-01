#!/usr/bin/env node
// Installed-runtime check: fresh root sessions, no native delegation/inference.
import assert from 'node:assert/strict';
import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import {createHash} from 'node:crypto';
import {execFileSync} from 'node:child_process';
import {pathToFileURL,fileURLToPath} from 'node:url';
import {withoutLaneMarkers} from '../../tests/pi-testkit/lane_markers.mjs';
import {resolvePiSdk} from '../../tests/pi-testkit/pi_sdk.mjs';
import {probePiAliases} from './pi_aliases_probe.mjs';

const sdk = resolvePiSdk();
const root = process.env.PI_CODING_AGENT_DIR ?? path.join(os.homedir(),'.pi/agent');
const repo = fileURLToPath(new URL('../../',import.meta.url));

process.env.PI_OFFLINE = '1';
let network=0,inference=0,cacheWrites=0;
globalThis.fetch=async()=>{network++;throw new Error('Offline validation: network blocked')};
const {ModelRuntime,SettingsManager,SessionManager,createAgentSession,DefaultResourceLoader}=await import(pathToFileURL(path.join(sdk,'dist/index.js')));
const {ReadOnlyAuthStorage}=await import(pathToFileURL(path.join(sdk,'dist/core/auth-storage.js')));
const read=p=>JSON.parse(fs.readFileSync(p,'utf8'));
// Child mode for probeWebActivation(): pi-web-access reads web-search.json from PI_CODING_AGENT_DIR once per
// process, so the managed file is exercised in a fresh process whose agent dir is a temp root.
if(process.env.PI_WEB_ACTIVATION_PROBE==='1'){
 const webNames=['web_search','source_check','fetch_content','get_search_content'];
 const settingsManager=SettingsManager.inMemory(read(path.join(root,'settings.json')),{projectTrusted:false});
 const cwd=os.tmpdir();
 const loader=new DefaultResourceLoader({cwd,agentDir:root,settingsManager,noThemes:true});
 loader.packageManager.installParsedSource=async()=>{throw new Error('Offline validation: package installation blocked')};
 await loader.reload({projectTrusted:false});
 assert.deepEqual(loader.getExtensions().errors,[]);
 const runtime=await ModelRuntime.create({modelsPath:path.join(root,'models.json'),allowModelNetwork:false,refreshOnCreate:false});
 const {session}=await createAgentSession({cwd,agentDir:root,modelRuntime:runtime,settingsManager,sessionManager:SessionManager.inMemory(cwd),resourceLoader:loader});
 let out;
 try{
  // session_start runs only when extensions are bound; that is where dynamic activation picks the tool set.
  await session.bindExtensions({});
  const allTools=loader.getExtensions().extensions.flatMap(e=>[...e.tools.values()]);
  const enable=allTools.find(t=>t.definition.name==='web_enable').definition;
  const before=session.getActiveToolNames();
  const result=await enable.execute('probe',{},undefined,undefined,undefined);
  const after=session.getActiveToolNames();
  const web=names=>names.filter(n=>n==='web_enable'||webNames.includes(n)).sort();
  out={toolActivation:read(path.join(root,'web-search.json')).toolActivation??'unset',
   webToolsRegistered:web(allTools.map(t=>t.definition.name)),
   activeWebToolsBeforeEnable:web(before),enableIsError:Boolean(result.isError),
   activeWebToolsAfterEnable:web(after),networkCalls:network,inferenceCalls:inference};
 }finally{session.dispose()}
 fs.writeSync(1,JSON.stringify(out)+'\n');
 process.exit(0);
}
// Managed web-search.json in a temp agent dir (the repo file, no local keys), loading the installed pinned
// pi-web-access (version checked above). The real agent dir is only read for the package, never written.
function probeWebActivation(){
 const temp=fs.mkdtempSync(path.join(os.tmpdir(),'pi-web-activation-'));
 try{
  fs.copyFileSync(path.join(repo,'dotfiles/pi/.pi/agent/web-search.json'),path.join(temp,'web-search.json'));
  fs.writeFileSync(path.join(temp,'settings.json'),JSON.stringify({packages:[path.join(root,'npm/node_modules/pi-web-access')]}));
  return JSON.parse(execFileSync(process.execPath,[fileURLToPath(import.meta.url)],{encoding:'utf8',timeout:120000,
   env:{...process.env,PI_WEB_ACTIVATION_PROBE:'1',PI_CODING_AGENT_DIR:temp}}));
 }finally{fs.rmSync(temp,{recursive:true,force:true})}
}
// Child mode for probeLaneTools(): the tools of a session with the names in PI_LANE_TOOLS_PROBE excluded, at its first turn,
// with every installed extension: the installed question tool puts itself back at every before_agent_start. bytes: the
// tools' schemas and the system prompt, without context files and skills.
if(process.env.PI_LANE_TOOLS_PROBE!==undefined){
 const settingsManager=SettingsManager.inMemory(read(path.join(root,'settings.json')),{projectTrusted:false});
 const cwd=os.tmpdir();
 const loader=new DefaultResourceLoader({cwd,agentDir:root,settingsManager,noThemes:true,noSkills:true,noContextFiles:true,disabledBuiltinExtensions:['mcp']});
 loader.packageManager.installParsedSource=async()=>{throw new Error('Offline validation: package installation blocked')};
 await loader.reload({projectTrusted:false});
 assert.deepEqual(loader.getExtensions().errors,[]);
 // The probe reads the real agent dir: credentials read-only, the models cache never written, inference blocked (as below).
 const probeCache=fs.existsSync(path.join(root,'models-store.json'))?read(path.join(root,'models-store.json')):{};
 const runtime=await ModelRuntime.create({credentials:new ReadOnlyAuthStorage(path.join(root,'auth.json')),modelsPath:path.join(root,'models.json'),allowModelNetwork:false,refreshOnCreate:false,modelsStore:{read:async id=>probeCache[id]?structuredClone(probeCache[id]):undefined,write:async()=>{throw new Error('Cache write blocked')},delete:async()=>{throw new Error('Cache delete blocked')}}});
 for(const key of ['stream','complete','streamSimple','completeSimple','streamDeferred','fetchDeferred','cancelDeferred','generateImages','classify'])runtime[key]=()=>{throw new Error('Inference blocked')};
 const {session}=await createAgentSession({cwd,agentDir:root,modelRuntime:runtime,settingsManager,sessionManager:SessionManager.inMemory(cwd),resourceLoader:loader,
  excludeTools:process.env.PI_LANE_TOOLS_PROBE.split(',').filter(Boolean)});
 let out;
 try{
  await session.bindExtensions({mode:'rpc',uiContext:new Proxy({},{get:()=>()=>()=>{}})});
  await session.extensionRunner.emitBeforeAgentStart({messageType:'user',prompt:'probe',images:[]},session._currentBaseSystemPromptOptions());
  const tools=session.agent.state.tools.map(({name,description,parameters})=>({name,description,parameters}));
  out={tools:session.getActiveToolNames().sort(),bytes:Buffer.byteLength(JSON.stringify(tools))+Buffer.byteLength(session.systemPrompt)};
  await session.extensionRunner.emit({type:'session_shutdown',reason:'quit'});
 }finally{session.dispose()}
 assert.equal(network,0);
 fs.writeSync(1,JSON.stringify(out)+'\n');
 process.exit(0);
}
// What `lane start` excludes from a Pi lane (PiExcludedTools in tools/loomux/internal/lane, #642) is matched by name, and Pi
// ignores a name it does not know: a package bump that renames one would bring the tool back to every lane.
function probeLaneTools(){
 const lane=['ask_user_question','edit','lane_wait','worktrunk'];
 const state=fs.mkdtempSync(path.join(os.tmpdir(),'pi-lane-tools-'));
 try{
  const {REX_BLOCK,HERDR_ENV,...env}=withoutLaneMarkers(process.env);
  const probe=excluded=>JSON.parse(execFileSync(process.execPath,[fileURLToPath(import.meta.url)],{encoding:'utf8',timeout:120000,
   env:{...env,PI_LANE_TOOLS_PROBE:excluded.join(','),XDG_STATE_HOME:state}}));
  const all=probe([]),left=probe(lane);
  for(const name of lane)assert(all.tools.includes(name),`Pi offers no tool named ${name}: update PiExcludedTools`);
  assert.deepEqual(left.tools,all.tools.filter(name=>!lane.includes(name)),'The tools left once a lane excludes them');
  return {root:all,excludingAll:left};
 }finally{fs.rmSync(state,{recursive:true,force:true})}
}
const protectedNames=['auth.json','models.json','models-store.json','trust.json','notify.json'].filter(p=>fs.existsSync(path.join(root,p)));
const digest=p=>createHash('sha256').update(fs.readFileSync(path.join(root,p))).digest('hex');
const hashes=Object.fromEntries(protectedNames.map(p=>[p,digest(p)]));
const settings=read(path.join(root,'settings.json'));
assert.equal(settings.defaultProvider,'google-ai-ultra');
assert.equal(settings.defaultModel,'gemini-4-neon');
assert.equal(settings.defaultThinkingLevel,'high');
assert.equal(settings.showHardwareCursor,true);
// The managed theme, loaded as Pi loads a themes/ file (the resource loaders below and in the probe pass noThemes):
// its JSON parses, every colour token and var reference resolves, and its name is the one settings select.
assert.equal(settings.theme,'merino-dark');
{
 const {loadThemeFromPath}=await import(pathToFileURL(path.join(sdk,'dist/modes/interactive/theme/theme.js')));
 const themeFile=path.join(root,'themes',`${settings.theme}.json`);
 assert.equal(loadThemeFromPath(themeFile).name,settings.theme,`Managed theme must load from ${themeFile}`);
}
assert(settings.enabledModels.includes('openai-codex/gpt-6-luna'),'Luna through openai-codex must be selectable');
assert.equal(settings.modelThinkingLevels['openai-codex/gpt-6-luna'],'high');
assert(!settings.enabledModels.includes('openai/gpt-6-luna'),'The openai sign-in Luna is retired');
for(const id of ['gemini-4-neon','gemini-4-hydrogen','gemini-4-carbon'])assert(settings.enabledModels.includes(`google-ai-ultra/${id}`),`Google AI Ultra ${id} must be selectable`);
assert(!settings.enabledModels.some(model=>model.startsWith('zai/')),'zai models are retired from the picker');
const store=path.join(root,'models-store.json');
const cache=fs.existsSync(store)?read(store):{};
const runtime=await ModelRuntime.create({credentials:new ReadOnlyAuthStorage(path.join(root,'auth.json')),modelsPath:path.join(root,'models.json'),allowModelNetwork:false,refreshOnCreate:false,modelsStore:{read:async id=>cache[id]?structuredClone(cache[id]):undefined,write:async()=>{cacheWrites++;throw new Error('Cache write blocked')},delete:async()=>{cacheWrites++;throw new Error('Cache delete blocked')}}});
for(const key of ['stream','complete','streamSimple','completeSimple','streamDeferred','fetchDeferred','cancelDeferred','generateImages','classify'])runtime[key]=()=>{inference++;throw new Error('Inference blocked')};
// refreshOnCreate:false leaves provider auth unknown: findInitialModel takes the settings default only when
// hasConfiguredAuth(defaultProvider) is true, else it silently falls back (no modelFallbackMessage). Interactive
// pi refreshes every provider at startup, so the default provider must be refreshed here too.
await runtime.refresh({allowNetwork:false,providers:['openai-codex',settings.defaultProvider]});
assert(runtime.getModel(settings.defaultProvider,settings.defaultModel),`Default model not resolved: ${settings.defaultProvider}/${settings.defaultModel}`);
// google-ai-ultra is a subscription sign-in (OAuth in auth.json, expiring after 7 days), never a synced key: the login is the user's.
const missingAuth=settings.defaultProvider==='google-ai-ultra'
 ?'No Google AI Ultra login for the default provider google-ai-ultra: run `/login google-ai-ultra` in pi yourself (it expires after 7 days), then rerun this check'
 :`No auth for default provider ${settings.defaultProvider}: run the bootstrap install with its key in secrets.zsh`;
assert(runtime.hasConfiguredAuth(settings.defaultProvider),missingAuth);
const settingsManager=SettingsManager.inMemory(settings,{projectTrusted:false});
const cwd=os.tmpdir();
const loader=new DefaultResourceLoader({cwd,agentDir:root,settingsManager,noThemes:true});
// Resource loading must not turn an offline probe into npm/git installation.
loader.packageManager.installParsedSource = async()=>{throw new Error('Offline validation: package installation blocked; resolve pinned caches first')};
await loader.reload({projectTrusted:false});
assert.deepEqual(loader.getExtensions().errors,[]);
assert.equal(settings.compaction,undefined,'No managed compaction override: Pi defaults apply');
// Pi's native compaction stays for every model. The one exception is pi-agy-acp's: it cancels Pi's compaction only while
// its own agy-acp model is active, since agy compacts its own conversation (docs/pi-agy-acp.md). The exception is the
// managed entry point itself, with exactly one handler, called here with Pi's real event shapes to prove that scope.
const agyAcpEntry=path.resolve(root,'packages/pi-agy-acp/index.ts');
// The one context_with_system handler allowed is pi-loomatic-core's lane prompt (#690): probed here, it returns nothing
// outside a delegated lane and, in one, the same messages without the docs section: nothing removed, added or summarized.
const lanePromptEntry=path.resolve(root,'packages/pi-loomatic-core/lane-prompt.ts');
for(const e of loader.getExtensions().extensions.filter(e=>e.handlers.has('context_with_system')||e.handlers.has('session_before_compact'))){
 if(path.resolve(e.resolvedPath??e.path)===lanePromptEntry){
  assert(!e.handlers.has('session_before_compact'),'lane-prompt never touches compaction');
  const handlers=e.handlers.get('context_with_system');
  assert.equal(handlers.length,1,'lane-prompt registers exactly one context_with_system handler');
  const messages=[
   {role:'system',content:'',sections:{preamble:'P',docs:'<docs>\nD\n</docs>',cwd:'<cwd>\n/w\n</cwd>'},timestamp:1},
   {role:'user',content:[{type:'text',text:'hi'}],timestamp:2},
   {role:'assistant',content:[{type:'text',text:'ok'}],timestamp:3},
  ];
  const LANE=/^(LOOMATIC_LANE|DOTFILES_LANE)/;
  const saved=Object.fromEntries(Object.entries(process.env).filter(([k])=>LANE.test(k)));
  const call=async env=>{
   for(const k of Object.keys(process.env))if(LANE.test(k))delete process.env[k];
   Object.assign(process.env,env);
   const given=structuredClone(messages);
   try{return await handlers[0]({type:'context_with_system',messages:given},{cwd})}
   finally{for(const k of Object.keys(process.env))if(LANE.test(k))delete process.env[k];Object.assign(process.env,saved);assert.deepEqual(given,messages,'lane-prompt never edits the event\'s own messages')}
  };
  assert.equal(await call({}),undefined,'lane-prompt leaves a root session\'s request to Pi');
  assert.deepEqual(await call({LOOMATIC_LANE:'verify-probe'}),{messages:[{...messages[0],sections:{preamble:'P',cwd:'<cwd>\n/w\n</cwd>'}},messages[1],messages[2]]},
   'in a lane, lane-prompt drops only the docs section');
  continue;
 }
 assert(!e.handlers.has('context_with_system')&&path.resolve(e.resolvedPath??e.path)===agyAcpEntry,`No extension may replace or cancel native context compaction: ${e.path}`);
 const handlers=e.handlers.get('session_before_compact');
 assert.equal(handlers.length,1,'pi-agy-acp registers exactly one compaction handler');
 for(const reason of ['manual','threshold','overflow']){
  const event={type:'session_before_compact',preparation:{},branchEntries:[],reason,willRetry:false};
  assert.deepEqual(await handlers[0](event,{model:{provider:'agy-acp'}}),{cancel:true},`pi-agy-acp cancels Pi compaction for its own model (${reason})`);
  for(const ctx of [{model:{provider:settings.defaultProvider}},{model:{provider:'openai-codex'}},{model:{provider:'anthropic'}},{}])
   assert.equal(await handlers[0](event,ctx),undefined,`pi-agy-acp never touches compaction for ${ctx.model?.provider??'no model'} (${reason})`);
 }
}
const skillNames=loader.getSkills().skills.map(s=>s.name).sort();
assert(!settings.packages.some(p=>JSON.stringify(p).includes('subagent')),'Native subagent packages must be inactive');
for(const source of ['./packages/pi-engram-memory','./packages/pi-loomatic-core','./packages/pi-render','./packages/pi-agy-acp']) assert.equal(settings.packages.filter(p=>(typeof p==='string'?p:p.source)===source).length,1);
for(const name of ['pi-engram-memory','pi-loomatic-core','pi-render','pi-agy-acp']) assert.equal(read(path.join(root,'packages',name,'package.json')).private,true);
// Pi's loader skips a package's declared extension whose file is absent without an error, so every entry point the
// installed manifests declare must be on disk and loaded (#644 shipped pi-aliases.ts uninstalled: no alias registered).
// The managed packages declare explicit files only (no directory, glob or override entry), which this holds them to.
const loadedPaths=new Set(loader.getExtensions().extensions.map(e=>path.resolve(e.resolvedPath??e.path)));
for(const name of ['pi-engram-memory','pi-loomatic-core','pi-render','pi-agy-acp']){
 const pkg=path.join(root,'packages',name);
 for(const entry of read(path.join(pkg,'package.json')).pi?.extensions??[]){
  const file=path.resolve(pkg,entry);
  assert(fs.statSync(file,{throwIfNoEntry:false})?.isFile(),`${name}: its declared extension ${entry} is not an installed file`);
  assert(loadedPaths.has(file),`${name}: its declared extension ${entry} did not load`);
 }
}
assert(!loader.getExtensions().extensions.some(e=>e.path.includes('pi-subagent')),'No native subagent extension may load');
assert(skillNames.includes('orchestration'),'Shared orchestration skill must be natively discovered');
assert.equal(loader.getSkills().skills.find(s=>s.name==='engram-memory')?.filePath,path.join(root,'skills/engram-memory/SKILL.md'));
// The shared skills skills/selection.toml selects for this home (an optional one only where its component is installed).
const whitelist=JSON.parse(execFileSync(path.join(repo,'installer/sync'),['codex-source-inventory','--home',os.homedir()],
 {encoding:'utf8'})).runtime_skills;
for(const name of whitelist){
 assert(skillNames.includes(name),name);
 const body=fs.readFileSync(path.join(root,'skills',name,'SKILL.md'),'utf8');
 assert(!/codex\/\.codex|~\/\.codex|references\/shared/.test(body),`Pi skill depends on Codex sources: ${name}`);
}
assert.deepEqual(loader.getSkills().diagnostics.filter(d=>d.type==='error'),[]);
// A frontmatter warning silently drops the skill (e.g. an unquoted ': ' in a description).
assert.deepEqual(loader.getSkills().diagnostics.filter(d=>whitelist.some(name=>String(d.path).includes(`/skills/${name}/`))),[],'Managed skill diagnostics');
assert(!skillNames.includes('use-railway'),'use-railway must be project-scoped, not loaded globally');
assert.equal(skillNames.filter(name=>name==='engram-memory').length,1,'One global memory skill is required');
assert(!whitelist.includes('engram-memory'),'Memory skill comes from the engram-memory component, not the shared selection too');
const promptNames=loader.getPrompts().prompts.map(p=>p.name);
for(const name of ['review','plan','handoff'])assert(promptNames.includes(name),`Managed prompt missing: ${name}`);
assert.deepEqual(loader.getPrompts().diagnostics.filter(d=>d.type==='error'),[]);
const finish=loader.getSkills().skills.filter(s=>s.name==='finish-pr');
assert.equal(finish.length,1,'One finish-pr skill is required');
assert.equal(finish[0].disableModelInvocation,true,'finish-pr must be user-invoked only');
const tools=loader.getExtensions().extensions.flatMap(e=>[...e.tools.keys()]).sort();
assert.equal(tools.filter(name=>name==='subagent').length,0);
assert(tools.includes('worktrunk'));
assert(!tools.some(name=>name.startsWith('mem_')),'Memory package must register no tools');
assert(!settings.packages.some(p=>String(typeof p==='string'?p:p.source).includes('pi-subagent-lite')));
const questionTool=loader.getExtensions().extensions.flatMap(e=>[...e.tools.values()]).find(t=>t.definition.name==='ask_user_question').definition;
assert.equal(questionTool.exposure,'model-only','Root questions must remain available in codemode only mode');
for(const item of read(path.join(repo,'dotfiles/pi/.pi/agent/settings.json')).packages){
 const source=typeof item==='string'?item:item.source;
 if(!source.startsWith('npm:'))continue;
 assert(settings.packages.some(p=>(typeof p==='string'?p:p.source)===source),`Managed pin missing: ${source}`);
 const split=source.lastIndexOf('@'),name=source.slice(4,split),version=source.slice(split+1);
 assert.equal(read(path.join(root,'npm/node_modules',name,'package.json')).version,version,`Installed package must match pin: ${name}`);
}
const sessions=[];
for(const choice of [{name:'root'}, {name:'manual-luna',id:'gpt-6-luna',thinking:'high'}]){
 const {session,modelFallbackMessage}=await createAgentSession({cwd,agentDir:root,modelRuntime:runtime,settingsManager,sessionManager:SessionManager.inMemory(cwd),resourceLoader:loader,...(choice.id?{model:runtime.getModel('openai-codex',choice.id),thinkingLevel:choice.thinking}:{})});
 try{
  assert.equal(modelFallbackMessage,undefined);assert.equal(session.model.provider,choice.id?'openai-codex':'google-ai-ultra');assert.equal(session.model.id,choice.id??'gemini-4-neon');assert.equal(session.thinkingLevel,choice.thinking??'high');assert.equal(session.messages.length,0);
  sessions.push({name:choice.name,model:session.model.id,thinking:session.thinkingLevel});
 }finally{session.dispose()}
}
assert(runtime.getModel('openai-codex','gpt-6-luna'),'Manual Luna model must resolve');
const selected=JSON.parse(fs.readFileSync(path.join(repo,'dotfiles/pi/.pi/agent/models.json'),'utf8'));
const resolvedModels=[];
for(const [provider,info] of Object.entries(selected.providers)){
 for(const metadata of info.models){
  const model=runtime.getModel(provider,metadata.id);
  assert(model,`Selected optional model not resolved: ${provider}/${metadata.id}`);
  assert.equal(model.reasoning,metadata.reasoning);
  resolvedModels.push(provider+'/'+metadata.id);
 }
}
// Managed openrouter/* picker entries come from Pi's built-in OpenRouter catalog (or models.json): each must resolve offline.
for(const ref of read(path.join(repo,'dotfiles/pi/.pi/agent/settings.json')).enabledModels.filter(ref=>ref.startsWith('openrouter/'))){
 assert(runtime.getModel('openrouter',ref.slice('openrouter/'.length)),`Managed OpenRouter model not resolved: ${ref}`);
 if(!resolvedModels.includes(ref))resolvedModels.push(ref);
}
// Managed web defaults: dynamic activation keeps web tools off until web_enable, with source_check disabled (Keenable, then DuckDuckGo).
const managedWeb=read(path.join(repo,'dotfiles/pi/.pi/agent/web-search.json'));
assert.equal(managedWeb.toolActivation,'dynamic','Managed web-search.json must use dynamic activation');
assert.equal(managedWeb.tools?.sourceCheck?.enabled,false,'Managed web-search.json must disable sourceCheck');
const webActivation=probeWebActivation();
const webTools=['fetch_content','get_search_content','web_enable','web_search'];
assert.equal(webActivation.toolActivation,'dynamic');
assert.deepEqual(webActivation.webToolsRegistered,webTools);
assert.deepEqual(webActivation.activeWebToolsBeforeEnable,['web_enable'],'A new session starts with only web_enable');
assert.equal(webActivation.enableIsError,false);
assert.deepEqual(webActivation.activeWebToolsAfterEnable,webTools,'web_enable must activate the managed set without source_check');
assert.equal(webActivation.networkCalls,0);assert.equal(webActivation.inferenceCalls,0);
const laneTools=probeLaneTools();
// The OpenAI aliases (#644): the extension through Pi's loader and the two-turn tool-call pairing, offline.
const piAliases=await probePiAliases({sdk,repo});
const installedWebToolActivation=fs.existsSync(path.join(root,'web-search.json'))?read(path.join(root,'web-search.json')).toolActivation??'unset':'absent';
for(const name of protectedNames) assert.equal(digest(name),hashes[name],`Protected file changed: ${name}`);
assert.equal(network,0);assert.equal(inference,0);assert.equal(cacheWrites,0);
console.log(JSON.stringify({status:'PASS',sessions,resolvedModels,skills:skillNames,prompts:promptNames,finishPrExpansion:true,piAliases,registeredExtensionTools:tools,networkCalls:network,inferenceCalls:inference,cacheWrites,protectedFilesUnchanged:true,laneTools,
 webActivation:{managedTempRoot:webActivation,installedToolActivation:installedWebToolActivation,note:'installed runtime is reported, not asserted: it changes only on bootstrap sync'}},null,2));
