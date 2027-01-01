#!/usr/bin/env node
// Offline local-package smoke: real config-only bootstrap, no npm installs,
// private registry, publication, core downloads or model calls. pi-render's
// lockfile is npm ci'd only by a full install, so here it has no node_modules
// and draws plain text (check_pi_render.mjs covers it with Shiki installed).
import assert from 'node:assert/strict';
import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import {execFileSync} from 'node:child_process';
import {pathToFileURL,fileURLToPath} from 'node:url';
import {resolvePiSdk} from '../../tests/pi-testkit/pi_sdk.mjs';
import {dropLaneMarkers} from '../../tests/pi-testkit/lane_markers.mjs';

assert.equal(process.argv.length,2,'No flags supported; this check never accesses a registry');
// The real user's pinned Go (installer/mise.toml's, under mise's installs as the installer finds them: MISE_DATA_DIR,
// else XDG_DATA_HOME's or ~/.local/share's mise) and module cache (as Go finds it: GOMODCACHE, else pkg/mod under
// GOPATH's first entry or ~/go), used read-only: builds are offline (GOPROXY=off) with a build cache of the check's
// own. Without them, an error naming the explicit install that puts them there.
const EXPLICIT_INSTALL='installer/sync install --yes --components engram-memory';
const userGo=repo=>{
 const home=os.homedir();
 const version=/^go = "([^"]+)"$/m.exec(fs.readFileSync(path.join(repo,'installer/mise.toml'),'utf8'))?.[1];
 assert(version,'installer/mise.toml pins no go');
 const miseData=process.env.MISE_DATA_DIR||path.join(process.env.XDG_DATA_HOME||path.join(home,'.local/share'),'mise');
 const go=path.join(miseData,'installs/go',version,'bin/go');
 const gopath=(process.env.GOPATH??'').split(path.delimiter)[0];
 const modCache=process.env.GOMODCACHE||(gopath?path.join(gopath,'pkg/mod'):path.join(home,'go/pkg/mod'));
 const usableGo=(()=>{try{fs.accessSync(go,fs.constants.X_OK);return fs.statSync(go).isFile();}catch{return false;}})();
 if(!usableGo)throw new Error(`The pinned Go ${version} is not at ${go}: run ${EXPLICIT_INSTALL} from the checkout once`);
 if(!path.isAbsolute(modCache)||!fs.statSync(modCache,{throwIfNoEntry:false})?.isDirectory())
  throw new Error(`No Go module cache at ${modCache}: run ${EXPLICIT_INSTALL} from the checkout once`);
 return {miseData,go,modCache};
};
// The check behaves the same inside a delegated lane: its coordinator phase runs as a coordinator, and no lane
// marker (LOOMATIC_LANE*, the former DOTFILES_LANE*, the shim PATH entries, the guard's Git hook pairs) reaches the fake environment, where
// lane would refuse lane_wait's call before the fake herdr runs.
dropLaneMarkers();
const repo=fileURLToPath(new URL('../../',import.meta.url));
const sdk=resolvePiSdk();
// The engram-memory component's Go commands build in the temporary home from these, never written.
const user=userGo(repo);
const base=fs.realpathSync(fs.mkdtempSync(path.join(os.tmpdir(),'pi-package-check-')));
const previous=process.env.PI_CODING_AGENT_DIR;
const previousOffline=process.env.PI_OFFLINE;
const previousEnv={HOME:process.env.HOME,PATH:process.env.PATH,HERDR_ENV:process.env.HERDR_ENV,HERDR_SOCKET_PATH:process.env.HERDR_SOCKET_PATH,LOOMATIC_LANE:process.env.LOOMATIC_LANE,XDG_STATE_HOME:process.env.XDG_STATE_HOME,
 ...Object.fromEntries(['BACKEND','JOB_REX','JOB_POLL_S'].map(key=>['LOOMUX_'+key,process.env['LOOMUX_'+key]]))};
// The job runner's variables: an inherited LOOMUX_* (a switched shell's) would win over the backend this check sets.
const setJobEnv=values=>{for(const [key,value] of Object.entries(values))process.env['LOOMUX_'+key]=value};
const originalFetch=globalThis.fetch;
let network=0;
try {
 const home=path.join(base,'home');
 const agent=path.join(home,'.pi/agent');
 const env={...process.env,HOME:home,PI_CODING_AGENT_DIR:agent,OPENROUTER_API_KEY:'',ANTHROPIC_API_KEY:'',ZAI_API_KEY:'',PYTHONDONTWRITEBYTECODE:'1',LOOMATIC_HERDR_AGENT_SETUP:'0',UV_PYTHON_DOWNLOADS:'never', // never the real Herdr CLI's integrations, never a CPython download
  MISE_DATA_DIR:user.miseData,GOMODCACHE:user.modCache,GOCACHE:path.join(base,'go-cache')};
 execFileSync(path.join(repo,'installer/sync'),['install','--yes','--packages','pi,engram-memory,herdr,mux','--skip-dependency-install','--home',home],{cwd:repo,env,stdio:['ignore','pipe','pipe']});
 // No host npm cache/dependency is needed: --skip-dependency-install syncs pi-render's files, not its node_modules.
 // loomem, built; its former names are no longer linked (#334, v0.4.0).
 const built=path.join(home,'.local/bin','loomem');
 assert(fs.statSync(built,{throwIfNoEntry:false})?.isFile(),`loomem was not built (a module go.sum pins missing from ${user.modCache}?): run ${EXPLICIT_INSTALL} from the checkout once`);
 for(const name of ['agent-memory','pi-memory','agent-memory-hook'])assert(!fs.lstatSync(path.join(home,'.local/bin',name),{throwIfNoEntry:false}),`the former name ${name} was installed`);
 const memory=path.join(agent,'packages/pi-engram-memory');
 for(const name of ['pi-engram-memory','pi-loomatic-core','pi-render','pi-agy-acp']){
  const metadata=JSON.parse(fs.readFileSync(path.join(agent,'packages',name,'package.json')));
  assert.equal(metadata.private,true);assert(!metadata.publishConfig);
  assert(!fs.existsSync(path.join(agent,'packages',name,'node_modules')));
 }
 const cwd=path.join(base,'cwd');fs.mkdirSync(cwd);
 process.env.PI_CODING_AGENT_DIR=agent;process.env.PI_OFFLINE='1';
 // lane_wait runs the installed neutral `lane`, which runs the lane engine in-process on Herdr, against a fake herdr.
 assert(fs.existsSync(path.join(home,'.local/bin/lane')),'lane_wait runs ~/.local/bin/lane when installed');
 const fakeBin=path.join(base,'bin');fs.mkdirSync(fakeBin);
 const herdrLog=path.join(base,'herdr.log');
 fs.writeFileSync(path.join(fakeBin,'herdr'),`#!/bin/sh
echo "$*" >> "${herdrLog}"
case "$1 $2 $4 $5" in
  "agent prompt"*) [ -n "$FAKE_CHECKPOINT" ] && mkdir -p "$HOME/.local/state/lane/$3/.meta" && printf '{"text": "%s"}\n' "$FAKE_CHECKPOINT" >> "$HOME/.local/state/lane/$3/.meta/checkpoints"
    # The lane writes its result to the file its prompt names (send --new-result's last paragraph).
    [ -n "$FAKE_RESULT" ] && printf '%s\n' "$4" | sed -n 's/^Write your whole result to \\(.*\\), in English;.*/\\1/p' | while read -r file; do printf 'findings\nRESULT: done\n' > "$file"; done
    echo '{"result":{"agent":{"agent_status":"working"}}}' ;;
  "agent wait --until working") case "$FAKE_RESUME" in
    timeout) echo '{"error":{"code":"timeout"}}' >&2; exit 1 ;;
    *) echo '{"result":{"agent":{"agent_status":"working"}}}' ;; esac ;;
  "agent wait"*) case "$FAKE_SETTLE" in
    hang) echo $$ > "${herdrLog}.pid"; exec sleep 30 ;;
    *) echo '{"result":{"agent":{"agent_status":"done"}}}' ;; esac ;;
  "pane list"*) echo '{"result":{"panes":[{"pane_id":"w1:p2","tab_id":"w1:t2","label":null,"agent_session":{"value":"pi-session"}}]}}' ;;
  # A bare agent's pane and that pane's shell (this check's own process): a send keys its assignment record to them
  # (refused when Herdr cannot tell, #234).
  "agent get"*) echo '{"result":{"agent":{"name":"'"$3"'","pane_id":"w1:p-'"$3"'","agent_status":"idle"}}}' ;;
  "pane process-info"*) echo '{"result":{"process_info":{"pane_id":"'"$4"'","shell_pid":${process.pid}}}}' ;;
  "tab list"*) echo '{"result":{"tabs":[{"tab_id":"w1:t2","label":"2"}]}}' ;;
esac
`,{mode:0o755});
 // No Herdr event bus: the installed lane never reaches this pane's real server.
 // The temporary home's state only (never an inherited XDG_STATE_HOME's), no inherited job runner variable.
 Object.assign(process.env,{HOME:home,PATH:`${fakeBin}:${process.env.PATH}`,HERDR_ENV:'1',HERDR_SOCKET_PATH:path.join(base,'no-herdr.sock'),XDG_STATE_HOME:path.join(home,'.local/state')});
 for(const key of ['BACKEND','JOB_REX','JOB_POLL_S'])delete process.env['LOOMUX_'+key];
 globalThis.fetch=async()=>{network++;throw new Error('No runtime network permitted')};
 const {SettingsManager,DefaultResourceLoader,createEventBus}=await import(pathToFileURL(path.join(sdk,'dist/index.js')));
 const settings=JSON.parse(fs.readFileSync(path.join(agent,'settings.json')));
 const packages=settings.packages.filter(p=>typeof p==='string'&&p.startsWith('./packages/'));
 assert.deepEqual(packages,['./packages/pi-engram-memory','./packages/pi-loomatic-core','./packages/pi-render','./packages/pi-agy-acp']);
 assert(!settings.packages.some(p=>JSON.stringify(p).includes('subagent')));
 const bus=createEventBus();
 const loader=new DefaultResourceLoader({cwd,agentDir:agent,noThemes:true,eventBus:bus,settingsManager:SettingsManager.inMemory({packages},{projectTrusted:false})});
 loader.packageManager.installParsedSource=async()=>{throw new Error('No resource-loader installs')};
 await loader.reload({projectTrusted:false});
 assert.deepEqual(loader.getExtensions().errors,[]);
 // Every explicit entry point the installed manifests declare is an installed file and loaded: Pi's loader skips an
 // absent one without an error (#673).
 const loadedPaths=new Set(loader.getExtensions().extensions.map(e=>path.resolve(e.resolvedPath??e.path)));
 for(const source of packages){
  const pkg=path.resolve(agent,source);
  for(const entry of JSON.parse(fs.readFileSync(path.join(pkg,'package.json'),'utf8')).pi?.extensions??[]){
   const file=path.resolve(pkg,entry);
   assert(fs.statSync(file,{throwIfNoEntry:false})?.isFile(),`${source}: its declared extension ${entry} is not an installed file`);
   assert(loadedPaths.has(file),`${source}: its declared extension ${entry} did not load`);
  }
 }
 assert.deepEqual(loader.getSkills().diagnostics.filter(x=>x.type==='error'),[]);
 const memories=loader.getSkills().skills.filter(s=>s.name==='engram-memory');
 assert.equal(memories.length,1);
 assert.equal(memories[0].filePath,path.join(agent,'skills/engram-memory/SKILL.md'));
 const tools=loader.getExtensions().extensions.flatMap(e=>[...e.tools.keys()]);
 assert.equal(tools.filter(n=>n==='subagent').length,0);
 assert(!tools.some(n=>n.startsWith('mem_')),'No memory extension tools expected');
 const memoryExtension=loader.getExtensions().extensions.find(e=>e.path===path.join(memory,'extensions/engram.ts'));
 assert(memoryExtension,'Memory recall/checkpoint extension must load from local sources');
 assert.equal(memoryExtension.tools.size,0);
 assert(memoryExtension.handlers.has('session_compact')&&memoryExtension.handlers.has('before_agent_start'));
 assert(!memoryExtension.handlers.has('session_before_compact'),'Memory must never cancel or replace compaction');
 // pi-render only draws: one tool renderer, one Markdown transformer (agy-acp's steps, #704) and the UI lifecycle
 // handlers of its prompt and footer; no tools, other handlers, commands, flags, keys or other renderers.
 // pi-agy-acp (#648) only registers its provider at load: no tools, commands or flags, and only the handlers that
 // keep the provider's state (its compaction gate is scoped to an agy-acp model); it starts no agy until a turn.
 const agyAcp=loader.getExtensions().extensions.find(e=>e.path===path.join(agent,'packages/pi-agy-acp/index.ts'));
 assert(agyAcp,'pi-agy-acp must load from local sources');
 for(const kind of ['tools','commands','flags','shortcuts'])assert.equal(agyAcp[kind].size,0,`pi-agy-acp registered ${kind}`);
 assert.deepEqual([...agyAcp.handlers.keys()].sort(),['session_before_compact','session_shutdown','session_start']);
 assert(!fs.existsSync(path.join(home,'.local/state/pi-agy-acp')),'pi-agy-acp prepared its private dir at load');
 const render=loader.getExtensions().extensions.find(e=>e.path===path.join(agent,'packages/pi-render/index.ts'));
 assert(render,'pi-render must load from local sources');
 for(const kind of ['tools','commands','flags','shortcuts','messageRenderers','entryRenderers'])assert.equal(render[kind].size,0,`pi-render registered ${kind}`);
 assert.deepEqual([...render.handlers.keys()].sort(),['agent_settled','agent_start','session_shutdown','session_start'],'pi-render handles only the UI lifecycle events');
 assert.equal(render.toolRenderers?.length,1);
 {
  // Without node_modules the rows still render, as plain text, and the failed Shiki import never throws.
  const theme={fg:(t,x)=>x,bold:x=>x,getFgAnsi:()=>'',getBgAnsi:()=>''};
  const read=render.toolRenderers[0]('read',()=>undefined);
  let redraws=0;
  const context={args:{path:'a.ts'},state:{},cwd,executionStarted:true,argsComplete:true,isPartial:false,expanded:true,isError:false,outputPad:1,keyText:()=>'ctrl+o',invalidate:()=>{redraws++}};
  const result={content:[{type:'text',text:'const a = 1;'}]};
  assert.deepEqual(read.renderResult(result,{expanded:true,isPartial:false},theme,context).render(40).map(l=>l.trimEnd()),['   ⎿  Read 1 line','      1  const a = 1;']);
  for(let i=0;i<100&&!redraws;i++)await new Promise(r=>setTimeout(r,10));
  assert.deepEqual(read.renderResult(result,{expanded:true,isPartial:false},theme,context).render(40).map(l=>l.trimEnd()),['   ⎿  Read 1 line','      1  const a = 1;']);
  assert.equal(read.renderCall({path:'a.ts'},theme,context).render(40)[0].replace(/\x1b\[[0-9;]*m/g,'').trimEnd(),' ⏺ Read(a.ts)');
 }
 // loomatic-core's rex-status.ts reports background lane/job waits as OSC 7501 child records only (Pi 1.12.0 owns root status); no tools, commands, flags, shortcuts or root lifecycle hooks.
 const rexStatus=loader.getExtensions().extensions.find(e=>e.path===path.join(agent,'packages/pi-loomatic-core/rex-status.ts'));
 assert(rexStatus,'rex-status.ts must load from local sources');
 for(const kind of ['tools','commands','flags','shortcuts','messageRenderers','entryRenderers'])assert.equal(rexStatus[kind].size,0,`rex-status.ts registered ${kind}`);
 assert(!rexStatus.handlers.has('session_before_compact')&&!rexStatus.handlers.has('context_with_system'),'rex-status.ts must not replace compaction or system context');
 for(const forbidden of ['agent_start','turn_start','tool_execution_start','tool_execution_end','turn_end','agent_end','agent_settled'])assert(!rexStatus.handlers.has(forbidden),`rex-status.ts must leave root status to Pi (registered ${forbidden})`);
 assert.deepEqual([...rexStatus.handlers.keys()].sort(),['session_shutdown','session_start'],'rex-status.ts registers only session_start and session_shutdown');
 // The coordinator waker adds job_wait, job_run (#332) and lane_wait, the lost-wake guard's two hooks, and runs nothing at startup.
 const waker=loader.getExtensions().extensions.find(e=>e.path===path.join(agent,'packages/pi-loomatic-core/index.ts'));
 assert(waker,'Herdr lane waker must load from local sources');
 assert.deepEqual([...waker.tools.keys()],['job_wait','job_run','lane_wait']);
 assert.equal(tools.filter(n=>n==='lane_wait').length,1);
 assert.equal(tools.filter(n=>n==='job_wait').length,1);
 assert.equal(tools.filter(n=>n==='job_run').length,1,'job_run starts loomux-job jobs (Pi cannot background bash)');
 assert(waker.handlers.has('message_end')&&waker.handlers.has('agent_settled')&&waker.handlers.has('session_shutdown'));
 assert(!waker.handlers.has('before_agent_start'),'naming is the Herdr autoname plugin, not a Pi hook');
 // The dialog bridge turns Pi's blocking prompts into herdr:blocked for Herdr's Pi integration:
 // one active:true per open prompt, one active:false per close, never below zero.
 const bridge=loader.getExtensions().extensions.find(e=>e.path===path.join(agent,'packages/pi-loomatic-core/blocked.ts'));
 assert(bridge,'Herdr dialog bridge must load from local sources');
 assert.equal(bridge.tools.size,0);
 const blocked=[];bus.on('herdr:blocked',data=>blocked.push(data));
 const fire=async(name,event)=>{for(const handler of bridge.handlers.get(name))await handler(event,{})};
 await fire('ui_prompt_end',{type:'ui_prompt_end',reason:'ui_prompt',kind:'confirm'});
 assert.deepEqual(blocked,[],'an end without a start emits nothing');
 await fire('ui_prompt_start',{type:'ui_prompt_start',reason:'ui_prompt',kind:'custom',title:' Pick a color '});
 await fire('ui_prompt_start',{type:'ui_prompt_start',reason:'ui_prompt',kind:'confirm'});
 await fire('ui_prompt_end',{type:'ui_prompt_end',reason:'ui_prompt',kind:'confirm'});
 await fire('ui_prompt_end',{type:'ui_prompt_end',reason:'ui_prompt',kind:'custom',title:'Pick a color'});
 await fire('ui_prompt_end',{type:'ui_prompt_end',reason:'ui_prompt',kind:'custom'});
 assert.deepEqual(blocked,[{active:true,label:'Pick a color'},{active:true,label:'Pi confirm prompt'},{active:false},{active:false}]);
 // The Herdr status reporter (herdr-status.ts) adds no tool; inside a Herdr pane it follows Pi's run and waits.
 const herdrStatus=loader.getExtensions().extensions.find(e=>e.path===path.join(agent,'packages/pi-loomatic-core/herdr-status.ts'));
 assert(herdrStatus,'Herdr status reporter must load from local sources');
 assert.equal(herdrStatus.tools.size,0);
 // The root notifier bridge adds no tool; it only watches the question tool's calls.
 const notifier=loader.getExtensions().extensions.find(e=>e.path===path.join(agent,'packages/pi-loomatic-core/root-notify.ts'));
 assert(notifier,'Root notifier bridge must load from local sources');
 assert.equal(notifier.tools.size,0);
 assert.deepEqual([...notifier.handlers.keys()],['tool_call'],'the root notifier registers only tool_call');
 // The lane guard bridge (#478) adds no tool; it only judges bash calls in a delegated lane.
 const laneGuard=loader.getExtensions().extensions.find(e=>e.path===path.join(agent,'packages/pi-loomatic-core/lane-guard.ts'));
 assert(laneGuard,'Lane guard bridge must load from local sources');
 assert.equal(laneGuard.tools.size,0);
 assert.deepEqual([...laneGuard.handlers.keys()],['tool_call'],'the lane guard registers only tool_call');
 // The lane prompt (#690) drops the docs section of the pinned Pi's real prompt in a lane, and nothing outside one.
 const lanePrompt=loader.getExtensions().extensions.find(e=>e.path===path.join(agent,'packages/pi-loomatic-core/lane-prompt.ts'));
 assert(lanePrompt,'Lane prompt must load from local sources');
 for(const kind of ['tools','commands','flags','shortcuts','messageRenderers','entryRenderers'])assert.equal(lanePrompt[kind].size,0,`lane-prompt registered ${kind}`);
 assert.deepEqual([...lanePrompt.handlers.keys()],['context_with_system'],'lane-prompt registers only context_with_system');
 assert.equal(lanePrompt.handlers.get('context_with_system').length,1,'lane-prompt registers one context_with_system handler');
 {
  const {buildSystemPromptState}=await import(pathToFileURL(path.join(sdk,'dist/core/system-prompt.js')));
  const state=buildSystemPromptState({cwd,toolSnippets:{read:'Read a file'},contextFiles:[{path:'AGENTS.md',content:'Rules.'}],sections:{engram_memory:'Notes.'},model:{id:'m',name:'M',provider:'p'}});
  assert.match(state.sections.docs??'',/^<docs>\nPi documentation/,'Pi renamed or moved its docs section: lane-prompt.ts drops it by name');
  const messages=[{role:'system',...state,timestamp:1},{role:'user',content:[{type:'text',text:'hi'}],timestamp:2}];
  const sent=async lane=>{
   if(lane)process.env.LOOMATIC_LANE='lane-a';else delete process.env.LOOMATIC_LANE;
   try{return (await lanePrompt.handlers.get('context_with_system')[0]({type:'context_with_system',messages:structuredClone(messages)},{cwd}))?.messages}
   finally{delete process.env.LOOMATIC_LANE}
  };
  const {docs,...rest}=state.sections;
  assert.equal(await sent(false),undefined,'a root session sends Pi\'s own prompt');
  assert.deepEqual(await sent(true),[{...messages[0],sections:rest},messages[1]],'a lane loses the docs section only');
 }
 // The context sanitizer drops display-only empty custom/user messages (such as pi-worktrunk transition cards)
 // before convertToLlm so google-interactions never receives `{ type: "text", text: "" }`.
 const sanitizer=loader.getExtensions().extensions.find(e=>e.path===path.join(agent,'packages/pi-loomatic-core/sanitize-context.ts'));
 assert(sanitizer,'Context sanitizer must load from local sources');
 for(const kind of ['tools','commands','flags','shortcuts','messageRenderers','entryRenderers'])assert.equal(sanitizer[kind].size,0,`sanitize-context registered ${kind}`);
 assert.deepEqual([...sanitizer.handlers.keys()],['context'],'sanitize-context registers only context');
 {
  const {convertToLlm}=await import(pathToFileURL(path.join(sdk,'dist/core/messages.js')));
  const input=[
   {role:'user',content:[{type:'text',text:'switch worktree'}],timestamp:1},
   {role:'custom',customType:'pi-worktrunk',content:'',display:true,details:{kind:'move'},timestamp:2},
   {role:'custom',customType:'pi-worktrunk-continuation',content:'Worktrunk invocation completed.',display:false,timestamp:3},
  ];
  let messages=input;
  for(const handler of sanitizer.handlers.get('context')){
   const res=await handler({type:'context',messages},{cwd});
   if(res?.messages)messages=res.messages;
  }
  assert.equal(messages.length,2,'empty pi-worktrunk transition card is dropped');
  assert.equal(messages[1].customType,'pi-worktrunk-continuation');
  const llm=convertToLlm(messages);
  assert.equal(llm.length,2);
  for(const m of llm){
   if(m.role==='user'&&Array.isArray(m.content)){
    for(const b of m.content)if(b.type==='text')assert.ok(b.text.length>0,'no empty text block reaches LLM');
   }
  }
 }
 delete process.env.LOOMATIC_LANE;
 const runtime=loader.getExtensions().runtime;
 const woken=[];const sent=[];runtime.sendMessage=(message,options)=>{woken.push(message.content);sent.push({message,options})};
 const waitEvents=[];bus.on('mux:lane-wait',data=>waitEvents.push(data));
 const laneWait=waker.tools.get('lane_wait').definition;
 const settle=async(count)=>{for(let i=0;i<200&&woken.length<count;i++)await new Promise(r=>setTimeout(r,50))};
 const lastWaits=()=>fs.readFileSync(herdrLog,'utf8').trim().split('\n').filter(l=>l.startsWith('agent wait'));
 // The lane resumes first, then the settled wait wakes the coordinator; the turn ends at once.
 const armed=await laneWait.execute('t1',{lane:'lane-a',timeout_minutes:1});
 assert.equal(armed.terminate,true,'lane_wait must end the turn so the follow-up wake can arrive');
 await settle(1);
 assert.deepEqual(waitEvents.slice(0,2),[{active:true,lane:'lane-a',label:'Waiting for lane-a'},{active:false,lane:'lane-a'}]);
 assert.deepEqual(lastWaits().slice(-2),['agent wait lane-a --until working --timeout 20000','agent wait lane-a --until idle --until done --until blocked --until unknown --timeout 60000']);  // a settled wait names unknown too (#221: a silent harness's error line)
 assert.match(woken[0],/lane-a settled: done/);
 // With a prompt it submits first, with the activity gate.
 await laneWait.execute('t1b',{lane:'lane-p',prompt:'do it',timeout_minutes:1});await settle(2);
 assert(fs.readFileSync(herdrLog,'utf8').includes('agent prompt lane-p do it --wait --until working --until blocked'));
 assert.match(woken[1],/lane-p settled: done/);
 // A stale dialog state that never resumes still gets the settled wait.
 process.env.FAKE_RESUME='timeout';
 await laneWait.execute('t2',{lane:'lane-b',timeout_minutes:1});await settle(3);
 assert.match(woken[2],/lane-b settled: done/);
 delete process.env.FAKE_RESUME;
 // An external signal wakes with the failure; a replaced wait stays silent.
 process.env.FAKE_SETTLE='hang';
 await laneWait.execute('t3',{lane:'lane-c',timeout_minutes:1});
 for(let i=0;i<100&&!lastWaits().some(l=>l==='agent wait lane-c --timeout 60000');i++)await new Promise(r=>setTimeout(r,50));
 // Re-arming an armed lane without a prompt keeps its wait (a looping model cannot cancel it).
 const again=await laneWait.execute('t3b',{lane:'lane-c',timeout_minutes:1});
 assert.equal(again.terminate,true);assert.match(again.content[0].text,/Already armed/);
 const replacedHang=fs.readFileSync(`${herdrLog}.pid`,'utf8');
 await laneWait.execute('t4',{lane:'lane-c',prompt:'next',timeout_minutes:1});
 await new Promise(r=>setTimeout(r,500));
 assert.equal(woken.length,3,'a replaced wait must not wake');
 // The new wait's own hang (`lane` adds a launcher step before the engine: it may come later than 500 ms).
 const alive=pid=>{try{process.kill(pid,0);return true}catch{return false}};
 const newHang=()=>{const text=fs.readFileSync(`${herdrLog}.pid`,'utf8');return text!==replacedHang&&alive(Number(text))?Number(text):0};
 for(let i=0;i<200&&!newHang();i++)await new Promise(r=>setTimeout(r,50));
 const hang=newHang();assert(hang>0,'the replacing wait reached its own agent wait');
 process.kill(hang,'SIGTERM');
 await settle(4);
 assert.equal(woken.length,4);assert.match(woken[3],/lane-c: the wait failed/);
 // A new task (new_result) replaces an armed plain wait with one that ends at its result file's RESULT: line.
 await laneWait.execute('t5',{lane:'lane-s',timeout_minutes:1});
 for(let i=0;i<100&&!lastWaits().some(l=>l==='agent wait lane-s --timeout 60000');i++)await new Promise(r=>setTimeout(r,50));
 // After the RESULT: line the wait lets the lane finish its turn, which this one has.
 delete process.env.FAKE_SETTLE;
 process.env.FAKE_RESULT='1';
 const switched=await laneWait.execute('t6',{lane:'lane-s',prompt:'write it',new_result:true,timeout_minutes:1});
 assert.equal(switched.terminate,true);assert.doesNotMatch(switched.content[0].text,/Already armed/);
 await settle(5);
 delete process.env.FAKE_RESULT;
 assert.equal(woken.length,5,'only the result file wait wakes');
 assert.match(woken[4],/lane-s\/result-\d{8}-\d{6}-\d+\.md ends with 'RESULT: done'\. The lane is done\./);
 // A checkpoint the lane records after the send wakes the coordinator too, with the re-arm command.
 process.env.FAKE_CHECKPOINT='night lanes may be released';
 await laneWait.execute('t7',{lane:'lane-k',prompt:'go',new_result:true,timeout_minutes:1});await settle(6);
 delete process.env.FAKE_CHECKPOINT;
 assert.equal(woken.length,6);
 assert.match(woken[5],/Herdr lane lane-k: CHECKPOINT night lanes may be released \(still \w+\); re-arm: lane wait lane-k\. /);
 // lane_wait wakes as a follow-up (its turn ended), each with a wake token for the lost-wake guard.
 assert(sent.every(({message,options})=>message.customType==='lane'&&options.deliverAs==='followUp'&&options.triggerTurn===true&&typeof message.details?.wake==='string'));
 const hook=async(name,event,ctx)=>{for(const handler of waker.handlers.get(name))await handler(event,ctx)};
 const busy={isIdle:()=>false},idle={isIdle:()=>true};
 // Every wake so far reached the conversation: the guard forgets them.
 for(const {message} of sent)await hook('message_end',{type:'message_end',message:{role:'custom',customType:message.customType,content:message.content,details:message.details}},idle);
 await hook('agent_settled',{type:'agent_settled',aborted:false},idle);
 assert.equal(woken.length,6,'a delivered wake is never sent again');
 // job_wait runs the installed loomux-job (Rex backend) on job records written here; no rex events, so it polls.
 const jobs=path.join(home,'.local/state/loomux-job/rex');fs.mkdirSync(jobs,{recursive:true,mode:0o700});
 fs.writeFileSync(path.join(fakeBin,'rex'),`#!/bin/sh
case "$*" in *"block inspect"*) echo '{"block":{"block_id":"block:9","window_id":"window:9"}}' ;; *) exit 1 ;; esac
`,{mode:0o755});
 setJobEnv({BACKEND:'rex',JOB_REX:path.join(fakeBin,'rex'),JOB_POLL_S:'0.05'});
 // Written whole and renamed into place, as loomux-job does: its poll reads a half-written record as gone.
 const writeAtomic=(file,text)=>{const temp=`${file}.${process.pid}.tmp`;fs.writeFileSync(temp,text,{mode:0o600});fs.renameSync(temp,file)};
 const writeJob=(name,state,extra={})=>writeAtomic(path.join(jobs,`${name}.json`),JSON.stringify({name,token:'t',state,block_id:'block:9',summary:'pnpm test',...extra}));
 const finishJob=(name,code)=>{writeAtomic(path.join(jobs,`${name}.result`),`loomux-job ${name}: exit ${code} after 1.0 s (pnpm test)\n${code?`RESULT: BLOCKED exit ${code}`:'RESULT: done'}\n`);writeJob(name,code?'failed':'done',{exit_code:code})};
 const jobWait=waker.tools.get('job_wait').definition;
 waitEvents.length=0; // lane_wait's events were checked above; only job_wait's from here
 writeJob('unit','running',{runner_pid:process.pid});writeJob('lint','running',{runner_pid:process.pid});
 const started=await jobWait.execute('j1',{jobs:['unit','lint'],timeout_minutes:1},undefined,undefined,busy);
 assert.equal(started.terminate,undefined,'job_wait must not end the turn');
 assert.match(started.content[0].text,/Waiting for unit, lint \(up to 1 min each\); each outcome arrives as a message\. Keep working/);
 assert.match((await jobWait.execute('j2',{jobs:['unit']},undefined,undefined,busy)).content[0].text,/Already waiting for unit\./);
 assert.deepEqual(waitEvents,[{active:true,lane:'job-unit',label:'Waiting for job unit'},{active:true,lane:'job-lint',label:'Waiting for job lint'}]);
 await new Promise(r=>setTimeout(r,400));
 assert.equal(woken.length,6,'a running job wakes nobody');
 finishJob('unit',0);await settle(7);
 assert.match(woken[6],/^loomux-job unit: exit 0 after 1\.0 s \(pnpm test\)\nRESULT: done$/);
 assert.equal(sent[6].message.customType,'loomux-job');assert.equal(sent[6].options.deliverAs,'steer');assert.equal(sent[6].options.triggerTurn,true);
 assert.deepEqual(waitEvents.at(-1),{active:false,lane:'job-unit'});
 // Esc cleared the queued steer before it reached the conversation: the settle sends it again, once.
 await hook('agent_settled',{type:'agent_settled',aborted:true},idle);
 assert.equal(woken.length,8);assert.equal(woken[7],woken[6]);assert.notEqual(sent[7].message.details.wake,sent[6].message.details.wake);
 await hook('agent_settled',{type:'agent_settled',aborted:false},idle);
 assert.equal(woken.length,8,'a wake sent while idle is not queued, so never re-sent');
 // A queued wake that reached the conversation (message_end) is not re-sent.
 await hook('message_end',{type:'message_end',message:{role:'assistant',content:[]}},busy);
 finishJob('lint',2);await settle(9);
 assert.match(woken[8],/RESULT: BLOCKED exit 2$/);
 await hook('message_end',{type:'message_end',message:{role:'custom',customType:'loomux-job',content:woken[8],details:sent[8].message.details}},busy);
 await hook('agent_settled',{type:'agent_settled',aborted:true},idle);
 assert.equal(woken.length,9);
 // An unknown job and a bad name: the failure arrives, or the call is refused.
 await jobWait.execute('j3',{jobs:['ghost']},undefined,undefined,idle);await settle(10);
 assert.match(woken[9],/^loomux-job wait ghost failed \(exit 1\): loomux-job wait: no job named ghost/);
 await assert.rejects(jobWait.execute('j4',{jobs:['Bad Name']},undefined,undefined,idle),/not a loomux-job name/);
 // The same guard covers lane_wait: a follow-up wake queued while busy and cleared is sent again. Its `lane` follows
 // LOOMUX_BACKEND, set to rex above for loomux-job: these lanes are Herdr's.
 setJobEnv({BACKEND:'herdr'});
 await laneWait.execute('t9',{lane:'lane-g',timeout_minutes:1},undefined,undefined,busy);await settle(11);
 assert.match(woken[10],/lane-g settled: done/);
 await hook('agent_settled',{type:'agent_settled',aborted:true},idle);
 assert.equal(woken.length,12);assert.equal(woken[11],woken[10]);assert.equal(sent[11].options.deliverAs,'followUp');
 // A re-arm without `prompt` after a result an earlier wait printed (lane-s's) arms a wait like any other (#234
 // retired the refusal over an unread result) and its outcome wakes the coordinator: from no terminal (the shared
 // "default" caller, whatever terminal runs this check) it is given again, marked so.
 const terminals={REX_BLOCK:process.env.REX_BLOCK,HERDR_PANE_ID:process.env.HERDR_PANE_ID};
 delete process.env.REX_BLOCK;delete process.env.HERDR_PANE_ID;
 try {
  await laneWait.execute('t10',{lane:'lane-s',timeout_minutes:1},undefined,undefined,idle);await settle(13);
 } finally {
  for(const [key,value] of Object.entries(terminals))if(value!==undefined)process.env[key]=value;
 }
 assert.equal(woken.length,13);
 assert.match(woken[12],/lane-s\/result-\d{8}-\d{6}-\d+\.md ends with 'RESULT: done' \(already delivered before: given again\)/);
 assert.doesNotMatch(woken[12],/not armed/);
 // lane_wait on Rex: the same tool runs the same `lane`, which follows LOOMUX_BACKEND to the Rex backend; the lane's
 // start record names its block, whose root status record goes from working (the resume) to done (settled).
 setJobEnv({BACKEND:'rex'});
 const rexLog=path.join(base,'rex.log'),rexLooks=path.join(base,'rex.looks');
 fs.writeFileSync(path.join(fakeBin,'rex'),`#!/bin/sh
echo "$*" >> "${rexLog}"
case "$*" in
  *"block inspect"*) echo '{"block":{"block_id":"block:9","window_id":"window:9"}}' ;;
  *"block call -b block:7 program_status"*) n=$(($(cat "${rexLooks}" 2>/dev/null || echo 0) + 1)); echo $n > "${rexLooks}"
    if [ $n -le 1 ]; then state=working; else state=done; fi
    printf '{"records":[{"state":"%s","updated_at":"2026-12-11T10:00:0%sZ"}]}\\n' $state $n ;;
  *) exit 1 ;;
esac
`,{mode:0o755});
 fs.mkdirSync(path.join(home,'.local/state/lane/lane-x/.meta'),{recursive:true});
 fs.writeFileSync(path.join(home,'.local/state/lane/lane-x/.meta/lane.json'),JSON.stringify({backend:'rex',pane_id:'block:7',kind:'pi',cwd}));
 waitEvents.length=0;
 const rexArmed=await laneWait.execute('t11',{lane:'lane-x',timeout_minutes:1},undefined,undefined,idle);
 assert.equal(rexArmed.terminate,true,'lane_wait on Rex ends the turn too');
 await settle(14);
 assert.equal(woken.length,14);
 assert.match(woken[13],/^Rex lane lane-x settled: done\./);
 assert.equal(sent[13].message.customType,'lane');assert.equal(sent[13].options.deliverAs,'followUp');
 assert.deepEqual(waitEvents,[{active:true,lane:'lane-x',label:'Waiting for lane-x'},{active:false,lane:'lane-x'}]);
 assert(fs.readFileSync(rexLog,'utf8').includes('--autostart=false block call -b block:7 program_status'));
 // job_wait on Herdr: the same tool runs the same loomux-job, which follows LOOMUX_BACKEND to its Herdr records.
 setJobEnv({BACKEND:'herdr'});
 const herdrJobs=path.join(home,'.local/state/loomux-job/herdr');fs.mkdirSync(herdrJobs,{recursive:true,mode:0o700});
 const writeHerdrJob=(name,state,extra={})=>writeAtomic(path.join(herdrJobs,`${name}.json`),JSON.stringify({name,token:'t',state,pane_id:'w1:p9',tab_id:'w1:t9',summary:'make build',...extra}));
 writeHerdrJob('build','running',{runner_pid:process.pid});
 waitEvents.length=0;
 const herdrStarted=await jobWait.execute('j7',{jobs:['build'],timeout_minutes:1},undefined,undefined,busy);
 assert.equal(herdrStarted.terminate,undefined,'job_wait on Herdr must not end the turn');
 await new Promise(r=>setTimeout(r,400));
 assert.equal(woken.length,14,'a running Herdr job wakes nobody');
 writeAtomic(path.join(herdrJobs,'build.result'),'loomux-job build: exit 0 after 1.0 s (make build)\nRESULT: done\n');
 writeHerdrJob('build','done',{exit_code:0});
 await settle(15);
 assert.match(woken[14],/^loomux-job build: exit 0 after 1\.0 s \(make build\)\nRESULT: done$/);
 assert.equal(sent[14].message.customType,'loomux-job');assert.equal(sent[14].options.deliverAs,'steer');
 assert.deepEqual(waitEvents,[{active:true,lane:'job-build',label:'Waiting for job build'},{active:false,lane:'job-build'}]);
 await hook('message_end',{type:'message_end',message:{role:'custom',customType:'loomux-job',content:woken[14],details:sent[14].message.details}},busy);
 // new_result (#234) runs `lane send <lane> <prompt> --new-result`: the lane engine allocates a result file in the
 // lane's directory, names it in the prompt and waits on it (here a checkpoint ends the wait and names it).
 process.env.FAKE_CHECKPOINT='halfway';
 const beforeNew=woken.length;
 await laneWait.execute('t12',{lane:'lane-n',prompt:'new task',new_result:true,timeout_minutes:1},undefined,undefined,idle);
 await settle(beforeNew+1);
 delete process.env.FAKE_CHECKPOINT;
 assert.equal(woken.length,beforeNew+1);
 const allocated=path.join(home,'.local/state/lane/lane-n/');
 assert.match(woken[beforeNew],/lane-n: CHECKPOINT halfway \(still \w+\); re-arm: lane wait lane-n\. /);
 assert(fs.readFileSync(herdrLog,'utf8').includes(`agent prompt lane-n new task\n\nWrite your whole result to ${allocated}result-`),'the prompt names the new result file');
 await hook('message_end',{type:'message_end',message:{role:'custom',customType:'lane',content:woken[beforeNew],details:sent[beforeNew].message.details}},busy);
 setJobEnv({BACKEND:'rex'});
 // Session shutdown stops a running wait silently and clears its Rex child record (an inactive event).
 writeJob('held','running',{runner_pid:process.pid});
 await jobWait.execute('j5',{jobs:['held'],timeout_minutes:1},undefined,undefined,idle);
 assert.deepEqual(waitEvents.at(-1),{active:true,lane:'job-held',label:'Waiting for job held'});
 const beforeShutdown=woken.length;
 await hook('session_shutdown',{type:'session_shutdown'},idle);
 assert.deepEqual(waitEvents.at(-1),{active:false,lane:'job-held'});
 await new Promise(r=>setTimeout(r,300));
 assert.equal(woken.length,beforeShutdown,'a wait stopped at shutdown stays silent');
 for(const key of ['BACKEND','JOB_REX','JOB_POLL_S'])delete process.env['LOOMUX_'+key];
 const storage=path.join(base,'memory-data');
 // loomem runs the one installed CLI (the engram-memory component).
 const status=JSON.parse(execFileSync(path.join(home,'.local/bin','loomem'),['status'],{cwd,encoding:'utf8',env:{...env,PI_ENGRAM_HOME:storage}}));
 assert.equal(status.enabled,false);assert.equal(status.installed,false);assert(!fs.existsSync(storage));
 // The optional Colab, Vast and Azure kits are one package, pi-gpu, inactive in the baseline: enabled whole, or through
 // the entry's extensions filter (as a kit's component enables it), it loads one command, /gpu, which offers only the
 // installed kits' providers (none in this home), and adds no model-callable tool (#227).
 assert.deepEqual(settings.packages.find(p=>p.source==='./packages/pi-gpu'),{source:'./packages/pi-gpu',extensions:[]});
 const gpu=async entry=>{
  const integrations=new DefaultResourceLoader({cwd,agentDir:agent,noSkills:true,noThemes:true,
   settingsManager:SettingsManager.inMemory({packages:[entry]},{projectTrusted:false})});
  integrations.packageManager.installParsedSource=async()=>{throw new Error('No installs')};
  await integrations.reload({projectTrusted:false});
  assert.deepEqual(integrations.getExtensions().errors,[]);
  return integrations.getExtensions().extensions;
 };
 const loaded=await gpu('./packages/pi-gpu');
 assert.deepEqual(loaded.flatMap(e=>[...e.commands.keys()]),['gpu'],'the package loads /gpu alone, once');
 assert(loaded.every(e=>e.tools.size===0),'UI packages must not add model tools');
 assert.deepEqual(await gpu({source:'./packages/pi-gpu',extensions:[]}),[],'the inactive entry loads no kit');
 assert.deepEqual((await gpu({source:'./packages/pi-gpu',extensions:['index.ts']})).flatMap(e=>[...e.commands.keys()]),
  ['gpu'],"a kit's filter loads /gpu");
 // A delegated lane (LOOMATIC_LANE, exported by lane start before Pi runs) registers lane_wait too: `lane start` excludes
 // it by Pi's --exclude-tools where the lane does not coordinate (#642). The dialog bridge stays active there.
 process.env.LOOMATIC_LANE='lane-probe';
 try {
  const lane=new DefaultResourceLoader({cwd,agentDir:agent,noSkills:true,noThemes:true,eventBus:createEventBus(),
   settingsManager:SettingsManager.inMemory({packages},{projectTrusted:false})});
  lane.packageManager.installParsedSource=async()=>{throw new Error('No resource-loader installs')};
  await lane.reload({projectTrusted:false});
  assert.deepEqual(lane.getExtensions().errors,[]);
  const laneExtensions=lane.getExtensions().extensions;
  const extensionAt=file=>laneExtensions.find(e=>e.path===path.join(agent,'packages/pi-loomatic-core',file));
  const laneWaker=extensionAt('index.ts');
  assert(laneWaker,'Herdr lane waker must still load in a lane');
  assert.deepEqual([...laneWaker.tools.keys()],['job_wait','job_run','lane_wait'],'A delegated lane starts and waits on its own loomux-job jobs, and registers lane_wait');
  assert(laneWaker.handlers.has('session_shutdown')&&laneWaker.handlers.has('agent_settled'),'A lane stops its job waits and guards their wakes');
  const laneBridge=extensionAt('blocked.ts');
  assert(laneBridge?.handlers.has('ui_prompt_start')&&laneBridge.handlers.has('ui_prompt_end'),'Dialog bridge must stay active in a lane');
 } finally {
  delete process.env.LOOMATIC_LANE;
 }
 assert.equal(network,0);
 console.log(JSON.stringify({status:'PASS',installationSource:'bootstrap-local-files',privateRegistryRequired:false,packageInstalls:0,hostCacheDependency:null,nativeSubagents:0,memorySkills:1,exactLocalSkillPath:true,memoryExtensionTools:0,memoryExtensionLoaded:true,localLauncher:true,renderOnlyRenderer:true,laneWaitTool:true,laneWaitResumesFirst:true,laneWaitSignalWakes:true,laneWaitCheckpointWakes:true,laneWaitInLane:true,laneWaitNewResult:true,jobWaitTool:true,jobWaitKeepsTurn:true,laneWaitOnRex:true,jobWaitOnHerdr:true,lostWakeGuard:true,readOnlyStatus:true,inferenceCalls:0,runtimeNetworkCalls:network},null,2));
} finally {
 if(previous===undefined)delete process.env.PI_CODING_AGENT_DIR;else process.env.PI_CODING_AGENT_DIR=previous;
 if(previousOffline===undefined)delete process.env.PI_OFFLINE;else process.env.PI_OFFLINE=previousOffline;
 for(const [key,value] of Object.entries(previousEnv))if(value===undefined)delete process.env[key];else process.env[key]=value;
 globalThis.fetch=originalFetch;
 fs.rmSync(base,{recursive:true,force:true});
}
