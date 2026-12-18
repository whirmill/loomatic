#!/usr/bin/env node
// Offline lifecycle check for the Engram recall/checkpoint extension: real Pi
// extension loader and pinned Engram core, disposable memory home and Git repos.
// No network, model calls or user memory. Requires `agent-memory install` once.
import assert from 'node:assert/strict';
import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import {execFileSync} from 'node:child_process';
import {pathToFileURL,fileURLToPath} from 'node:url';
import {resolvePiSdk} from '../../tests/pi-testkit/pi_sdk.mjs';
import {dropLaneMarkers} from '../../tests/pi-testkit/lane_markers.mjs';

// The disposable Git repos and memory home behave the same inside a delegated lane: no lane marker reaches them.
dropLaneMarkers();
const repo=fileURLToPath(new URL('../../',import.meta.url));
const installed=path.join(os.homedir(),'.local/share/pi-engram-memory/runtime');
assert(fs.existsSync(installed),'Install the pinned core once with `agent-memory install`');
// The installed memory CLI (the engram-memory component's Go command), copied into each disposable HOME: run there,
// never in the real home.
const binary=path.join(os.homedir(),'.local/bin/agent-memory');
const usable=file=>{try{fs.accessSync(file,fs.constants.X_OK);return fs.statSync(file).isFile();}catch{return false;}};
assert(usable(binary),'Install agent-memory with `python3 installer/sync.py install --yes --components engram-memory`');
const sdk=resolvePiSdk();
const base=fs.realpathSync(fs.mkdtempSync(path.join(os.tmpdir(),'pi-engram-ext-')));
// The thin package as committed: the extension runs the CLI the engram-memory component installs at
// ~/.local/bin/agent-memory, here a disposable HOME's copy of the installed one.
const pkg=path.join(base,'package');
fs.cpSync(path.join(repo,'pi-packages/pi-engram-memory'),pkg,{recursive:true,filter:s=>!s.includes('node_modules')});
const installCli=home=>{const target=path.join(home,'.local/bin/agent-memory');
 fs.mkdirSync(path.dirname(target),{recursive:true});fs.copyFileSync(binary,target);fs.chmodSync(target,0o755);
 return target;};
const home=path.join(base,'memory');
const previous=process.env.PI_ENGRAM_HOME;
process.env.PI_ENGRAM_HOME=home;
const run=(cwd,args,input)=>JSON.parse(execFileSync(cli,args,{cwd,input,encoding:'utf8',env:process.env}));
// The Python era's files, as an earlier sync left them, are never used: here a former CLI and interpreter link that
// always fail.
const previousHome=process.env.HOME,linkHome=path.join(base,'home');
const failing=path.join(base,'failing');
fs.writeFileSync(failing,'#!/bin/sh\necho wrong program >&2\nexit 1\n',{mode:0o755});
const link=(home,rel,target)=>{fs.mkdirSync(path.dirname(path.join(home,rel)),{recursive:true});
 fs.symlinkSync(target,path.join(home,rel));};
link(linkHome,'.local/lib/loomatic/python3',failing);
link(linkHome,'.local/share/agent-memory/engram_memory.py',failing);
const cli=installCli(linkHome);
process.env.HOME=linkHome;
try {
 // Reuse the verified pinned binary; the receipt check still applies.
 fs.mkdirSync(path.join(home,'runtime'),{recursive:true,mode:0o700});
 fs.writeFileSync(path.join(home,'memory.json'),JSON.stringify({format:1,application:'pi-engram-memory'}));
 for(const name of ['projects','backups'])fs.mkdirSync(path.join(home,name),{mode:0o700});
 fs.cpSync(path.join(installed,'3.4.0'),path.join(home,'runtime/3.4.0'),{recursive:true});
 const enabledRepo=path.join(base,'enabled'),plainRepo=path.join(base,'disabled'),outside=path.join(base,'outside');
 for(const dir of [enabledRepo,plainRepo]){fs.mkdirSync(dir);execFileSync('git',['init','-q','-b','feat/demo',dir]);}
 fs.mkdirSync(outside);
 // On by default: no enable step. Opt-out is per repository.
 run(plainRepo,['disable','--confirm']);
 run(enabledRepo,['save','--title','Use native compaction','--topic','pi/context','--type','decision','--evidence','fixture','--confirm'],'Pi native compaction manages context.');

 const {SettingsManager,DefaultResourceLoader}=await import(pathToFileURL(path.join(sdk,'dist/index.js')));
 const loader=new DefaultResourceLoader({cwd:enabledRepo,agentDir:path.join(base,'agent'),noThemes:true,
  settingsManager:SettingsManager.inMemory({packages:[pkg]},{projectTrusted:false})});
 loader.packageManager.installParsedSource=async()=>{throw new Error('No installs')};
 await loader.reload({projectTrusted:false});
 assert.deepEqual(loader.getExtensions().errors,[]);
 const ext=loader.getExtensions().extensions.find(e=>e.path===path.join(pkg,'extensions/engram.ts'));
 assert(ext,'extension loaded');assert.equal(ext.tools.size,0);
 const notes=[];
 const ctx=cwd=>({cwd,hasUI:true,ui:{notify:(m,l)=>notes.push([l,m])}});
 const fire=async(name,event,c)=>{for(const h of ext.handlers.get(name)??[])await h(event,c);};
 const start=async cwd=>{
  const event={type:'before_agent_start',messageType:'user',prompt:'x',systemPrompt:'',systemPromptOptions:{sections:{}}};
  await fire('session_start',{type:'session_start',reason:'startup'},ctx(cwd));
  await fire('before_agent_start',event,ctx(cwd));
  return event.systemPromptOptions.sections.engram_memory;
 };

 // Without the engram-memory component (no installed CLI) the extension is silent: no recall, no warning.
 const bareHome=path.join(base,'bare-home');
 fs.mkdirSync(bareHome);
 process.env.HOME=bareHome;
 assert.equal(await start(enabledRepo),undefined,'no installed CLI: nothing injected');
 assert.deepEqual(notes,[],'no installed CLI: silent');
 process.env.HOME=linkHome;
 assert.equal(await start(plainRepo),undefined,'disabled repo: nothing injected');
 assert.equal(await start(outside),undefined,'outside Git: nothing injected');
 const recall=await start(enabledRepo);
 assert.match(recall,/Engram project memory is active/);
 assert.match(recall,/agent-memory search/);
 assert.match(recall,/Use native compaction \(project:1, pi\/context\)/);

 const summary='## Goal\nShip demo.\n\n## Key Decisions\n- Keep it small.\n\n## Next Steps\n1. api_key=supersecretvalue123 run checks\n';
 await fire('session_compact',{type:'session_compact',reason:'threshold',fromExtension:false,willRetry:false,
  compactionEntry:{type:'compaction',summary,firstKeptEntryId:'x',tokensBefore:1}},ctx(enabledRepo));
 assert(notes.some(([,m])=>m.includes('sessions/feat/demo')),JSON.stringify(notes));
 const after=await start(enabledRepo);
 assert.match(after,/Last checkpoint for this branch/);
 assert.match(after,/Ship demo/);
 assert(!after.includes('supersecretvalue123'),'checkpoint secrets are redacted');
 await fire('session_compact',{type:'session_compact',reason:'manual',fromExtension:false,willRetry:false,
  compactionEntry:{type:'compaction',summary,firstKeptEntryId:'x',tokensBefore:1}},ctx(plainRepo));
 assert.equal(fs.readdirSync(path.join(home,'projects')).length,1,'no store created for a disabled repo');
 // An installed CLI that is not an executable file (a directory, a file without x) is no CLI: silent too.
 for(const unusable of ['directory','no x']){
  const brokenHome=path.join(base,`broken-home-${unusable.replace(' ','-')}`);
  const target=path.join(brokenHome,'.local/bin/agent-memory');
  if(unusable==='directory')fs.mkdirSync(target,{recursive:true});
  else {installCli(brokenHome);fs.chmodSync(target,0o644);}
  process.env.HOME=brokenHome;
  notes.length=0;
  assert.equal(await start(enabledRepo),undefined,`no recall without a usable CLI (${unusable})`);
  assert.deepEqual(notes,[],`no usable CLI (${unusable}): silent`);
 }
 console.log(JSON.stringify({status:'PASS',onByDefault:true,missingCliSilent:true,recallInjected:true,disabledRepoSilent:true,outsideGitSilent:true,checkpointSaved:true,
  checkpointRecalled:true,secretsRedacted:true,formerPythonIgnored:true,unusableCliSilent:true,tools:0,networkCalls:0,inferenceCalls:0}));
} finally {
 if(previous===undefined)delete process.env.PI_ENGRAM_HOME;else process.env.PI_ENGRAM_HOME=previous;
 if(previousHome===undefined)delete process.env.HOME;else process.env.HOME=previousHome;
 fs.rmSync(base,{recursive:true,force:true});
}
