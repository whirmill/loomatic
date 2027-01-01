#!/usr/bin/env node
// Installed-runtime check of pi-render with real Shiki: the package installed in the Pi agent dir
// (PI_CODING_AGENT_DIR or ~/.pi/agent) with the node_modules the bootstrap's npm ci put there. Loads it
// through Pi's resource loader, highlights every grammar, slices a 5,000-line block in the background,
// draws the `❯ ` prompt with Pi's real editor and the footer with Pi's real width helpers, and reports the cold
// start. Read-only and offline: it never installs, writes the agent dir or calls a model.
import assert from 'node:assert/strict';
import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import {execFileSync} from 'node:child_process';
import {createRequire} from 'node:module';
import {pathToFileURL,fileURLToPath} from 'node:url';
import {resolvePiSdk} from '../../tests/pi-testkit/pi_sdk.mjs';

const repo=fileURLToPath(new URL('../../',import.meta.url));
const root=process.env.PI_CODING_AGENT_DIR??path.join(os.homedir(),'.pi/agent');
const pkg=path.join(root,'packages/pi-render');
const remedy='run installer/sync install --yes to sync pi-render and npm ci its lockfile';
globalThis.fetch=async()=>{throw new Error('Offline check: network blocked')};
process.env.PI_OFFLINE='1';

assert(fs.existsSync(path.join(pkg,'index.ts')),`pi-render is not installed in ${root}: ${remedy}`);
const lockfile=fs.readFileSync(path.join(repo,'pi-packages/pi-render/package-lock.json'));
assert(fs.readFileSync(path.join(pkg,'package-lock.json')).equals(lockfile),`the installed pi-render lockfile differs from the repository: ${remedy}`);
assert(fs.existsSync(path.join(pkg,'node_modules/@shikijs/primitive/package.json')),`pi-render has no node_modules (Shiki): ${remedy}`);
const lock=JSON.parse(lockfile);
for(const [key,entry] of Object.entries(lock.packages)){
 if(!key)continue;
 const installed=JSON.parse(fs.readFileSync(path.join(pkg,key,'package.json'),'utf8'));
 assert.equal(installed.version,entry.version,`${key} is not the locked version: ${remedy}`);
}
const size=execFileSync('du',['-sk',path.join(pkg,'node_modules')],{encoding:'utf8'}).split(/\s+/)[0];

// Cold start: Shiki's core and the TypeScript grammar, then a first 200-line block.
const coldStarted=performance.now();
const {Highlighter,ROLES,GRAMMARS,LIMITS}=await import(pathToFileURL(path.join(pkg,'src/highlight.ts')));
const highlighter=new Highlighter();
const sample=Array.from({length:200},(_,i)=>`export function f${i}(a: number, b: string): string { return \`\${a}-\${b}\`; } // ${i}`);
const first=await highlighter.highlight(sample,'typescript');
const coldMs=performance.now()-coldStarted;
assert.equal(highlighter.unavailable,undefined,`Shiki did not load: ${highlighter.unavailable}`);
assert.equal(first?.length,200);
const coldSlice=highlighter.longestSliceMs;

// Every grammar yields the Pi theme roles it should.
const SAMPLES={
 typescript:['const a: number = 1; // c','syntaxKeyword','syntaxType','syntaxComment'],
 tsx:['const x = <A b={1} />;','syntaxKeyword','syntaxType'],
 javascript:['function f() { return "s"; }','syntaxKeyword','syntaxFunction','syntaxString'],
 jsx:['const x = <a href="y" />;','syntaxKeyword','syntaxString'],
 python:['def f(x):\n    return "a"  # c','syntaxKeyword','syntaxFunction','syntaxComment'],
 shellscript:['echo "$HOME" | grep -c x','syntaxString','syntaxVariable'],
 json:['{"a": 1, "b": true}','syntaxVariable','syntaxNumber'],
 jsonc:['{ // c\n "a": 1 }','syntaxComment','syntaxNumber'],
 yaml:['a: 1\nb: "y"','syntaxKeyword','syntaxString'],
 toml:['[t]\nk = "v"','syntaxVariable','syntaxString'],
 markdown:['# Title\n[l](http://x) `c`','mdHeading','mdLink'],
 go:['package main\nfunc main() {}','syntaxKeyword','syntaxFunction'],
 rust:['fn main() { let x: i32 = 1; }','syntaxKeyword','syntaxType','syntaxNumber'],
 lua:['local x = 1 -- c','syntaxKeyword','syntaxComment'],
 sql:['SELECT a FROM t WHERE b = 1','syntaxKeyword','syntaxNumber'],
 html:['<div class="a">x</div>','syntaxKeyword','syntaxString'],
 css:['.a { color: red; }','syntaxFunction','syntaxVariable'],
 dockerfile:['FROM node:24\nRUN echo hi','syntaxKeyword'],
 diff:['@@ -1 +1 @@\n-a\n+b','toolDiffAdded','toolDiffRemoved'],
};
assert.deepEqual(Object.keys(SAMPLES).sort(),Object.keys(GRAMMARS).sort());
const perLanguage={};
for(const [lang,[code,...roles]] of Object.entries(SAMPLES)){
 const started=performance.now();
 const tokens=await highlighter.highlight(code.split('\n'),lang);
 perLanguage[lang]=Math.round(performance.now()-started);
 const seen=new Set(tokens?.flat().map(t=>ROLES[t.role]).filter(Boolean));
 for(const role of roles)assert(seen.has(role),`${lang}: no ${role} in ${JSON.stringify([...seen])}`);
}

// 5,000 lines on a warm grammar: background slices keep the event loop free; the first 2,000 lines get tokens.
const big=Array.from({length:5000},(_,i)=>`const value${i}: string = \`\${${i}}\` + "x"; // line ${i}`);
highlighter.longestSliceMs=0;
let gap=0,last=performance.now();
const ticker=setInterval(()=>{const now=performance.now();gap=Math.max(gap,now-last);last=now},1);
const bigStarted=performance.now();
const bigTokens=await highlighter.highlight(big,'typescript');
const bigMs=performance.now()-bigStarted;
clearInterval(ticker);
assert.equal(bigTokens.length,LIMITS.maxLines);
// Logged below; only a gross regression fails (scheduling jitter, GC or a loaded machine stretch one slice; a
// slice is about 8 ms of chunks of at most LIMITS.maxChunk lines, and one unsliced pass takes far longer).
const WARM_SLICE_FAIL_MS=150;
if(highlighter.longestSliceMs>=40)console.warn(`pi-render runtime: a warm slice took ${highlighter.longestSliceMs.toFixed(1)} ms (expected about 10 ms; fails at ${WARM_SLICE_FAIL_MS} ms)`);
assert(highlighter.longestSliceMs<WARM_SLICE_FAIL_MS,`a warm slice took ${highlighter.longestSliceMs.toFixed(1)} ms`);

// Through Pi's own loader: the package loads with one tool renderer and the four UI event handlers, and its
// rows get Shiki colours from the theme after the background job redraws them.
const {SettingsManager,DefaultResourceLoader}=await import(pathToFileURL(path.join(resolvePiSdk(),'dist/index.js')));
const cwd=fs.mkdtempSync(path.join(os.tmpdir(),'pi-render-check-'));
try{
 const loader=new DefaultResourceLoader({cwd,agentDir:root,noThemes:true,settingsManager:SettingsManager.inMemory({packages:['./packages/pi-render']},{projectTrusted:false})});
 loader.packageManager.installParsedSource=async()=>{throw new Error('Offline check: package installation blocked')};
 await loader.reload({projectTrusted:false});
 assert.deepEqual(loader.getExtensions().errors,[]);
 const extension=loader.getExtensions().extensions.find(e=>e.path===path.join(pkg,'index.ts'));
 assert(extension,'pi-render did not load');
 for(const kind of ['tools','commands','flags','shortcuts','messageRenderers','entryRenderers'])assert.equal(extension[kind].size,0,`pi-render registered ${kind}`);
 assert.deepEqual([...extension.handlers.keys()].sort(),['agent_settled','agent_start','session_shutdown','session_start'],'pi-render handles only the UI lifecycle events');
 for(const list of extension.handlers.values())assert.equal(list.length,1);
 assert.equal(extension.toolRenderers?.length,1);
 const fg=token=>`\x1b[38;5;${100+[...ROLES,'accent','success','error','muted','dim','toolTitle','toolOutput','warning','toolDiffContext'].indexOf(token)}m`;
 const theme={fg:(t,x)=>`${fg(t)}${x}\x1b[39m`,bold:x=>x,getFgAnsi:fg,getBgAnsi:()=>'\x1b[48;5;1m'};
 const read=extension.toolRenderers[0]('read',()=>undefined);
 let redraws=0;
 const context={args:{path:'src/a.rs'},state:{},cwd,executionStarted:true,argsComplete:true,isPartial:false,expanded:true,isError:false,outputPad:1,keyText:()=>'ctrl+o',invalidate:()=>{redraws++}};
 const result={content:[{type:'text',text:'fn main() { let x: i32 = 1; }'}]};
 read.renderResult(result,{expanded:true,isPartial:false},theme,context).render(80);
 for(let i=0;i<500&&!redraws;i++)await new Promise(resolve=>setTimeout(resolve,10));
 assert.equal(redraws,1,'the row was not redrawn after highlighting');
 const lines=read.renderResult(result,{expanded:true,isPartial:false},theme,context).render(80);
 assert(lines[1].includes(`${fg('syntaxKeyword')}fn`),`no Shiki colour in ${JSON.stringify(lines[1])}`);

 // The prompt and the footer with Pi's real CustomEditor and pi-tui width helpers.
 const {visibleWidth,CURSOR_MARKER,Markdown}=await import(pathToFileURL(createRequire(path.join(resolvePiSdk(),'package.json')).resolve('@earendil-works/pi-tui')));
 const ui=[];
 const ctx={mode:'tui',hasUI:true,cwd,model:{provider:'local-provider',id:'google/gemini-4-neon',reasoning:true,contextWindow:1048576},modelRegistry:{isUsingOAuth:()=>false},
  sessionManager:{getCwd:()=>cwd,getEntries:()=>[{type:'message',message:{role:'assistant',usage:{input:1200,output:4800,cacheRead:92000,cacheWrite:0,cost:{total:0.14}}}}],getSessionId:()=>'s',getLeafId:()=>'l',getSessionName:()=>undefined},
  getContextUsage:()=>({tokens:125000,contextWindow:1048576,percent:11.9}),
  ui:{theme,getEditorComponent:()=>undefined,setEditorComponent:f=>ui.push(f),setFooter:f=>ui.push(f)}};
 // Pi's runner binds the action methods after loading (bindCore); this check stands in for the thinking level.
 loader.getExtensions().runtime.getThinkingLevel=()=>'high';
 const handler=event=>extension.handlers.get(event)[0];
 assert.equal(await handler('session_start')({type:'session_start',reason:'startup'},ctx),undefined);
 assert.equal(ui.length,2,'session_start sets the editor and the footer');
 // A step agy ran (pi-agy-acp's text) through Pi's real Markdown: the card's rows, each on a line of its own, nothing wider than the pane.
 const {transformer,messageTypes}=extension.markdownTransformer;
 assert(messageTypes.has('assistant')&&!messageTypes.has('changelog'),'the cards are drawn in the answer, not in Pi notices');
 const same=text=>text;
 const markdownTheme=Object.fromEntries(['heading','link','linkUrl','code','codeBlock','codeBlockBorder','quote','quoteBorder','hr','listBullet','bold','italic','strikethrough','underline'].map(key=>[key,same]));
 const draw=(text,width)=>new Markdown(text,1,0,markdownTheme,undefined,{transform:(markdown,availableWidth)=>transformer(markdown,{messageType:'assistant',isStreaming:false,availableWidth})}).render(width);
 const step='› edit: a.txt\n```diff\n 1 alpha\n-2 be`ta\n+2 delta\n```\n';
 assert.deepEqual(draw(step,60).map(line=>line.replace(/\x1b\[[0-9;]*m/g,'').replace(/\u00a0/g,' ').trimEnd()),
  [' ⏺ Update(a.txt)','   ⎿  Updated a.txt with 1 addition and 1 removal','      1   alpha','      2 - be`ta','      2 + delta','']);
 for(const width of [12,24,60])for(const line of draw(step,width))assert(visibleWidth(line)<=width,`a card row is wider than ${width}`);
 let renders=0;
 const fakeTui={terminal:{rows:20,columns:80},requestRender:()=>{renders++}};
 const editorTheme={borderColor:t=>t,selectList:{selectedPrefix:t=>t,selectedText:t=>t,description:t=>t,scrollInfo:t=>t,noMatch:t=>t}};
 const editor=ui[0](fakeTui,editorTheme,{matches:()=>false,getKeys:()=>[]});
 assert.equal(editor.constructor.name,'PromptEditor');
 assert.equal(editor.getPaddingX(),2);
 editor.setPaddingX(0);assert.equal(editor.getPaddingX(),2,'setPaddingX keeps room for the prompt');
 editor.focused=true;
 const cells=line=>visibleWidth(line);
 for(const text of ['','hello','first\nsecond\nthird']){
  editor.setText(text);
  const rows=editor.render(40);
  assert(rows.every(row=>cells(row)===40),`editor rows change width: ${JSON.stringify(rows)}`);
  assert(rows[1].startsWith(`${fg('accent')}❯\x1b[39m `),`no prompt in ${JSON.stringify(rows[1])}`);
  assert(rows.slice(2,-1).every(row=>row.startsWith('  ')),'continuation rows keep their padding');
  const cursorRow=rows.find(row=>row.includes(CURSOR_MARKER));
  assert(cursorRow,'the hardware cursor marker is kept');
  assert.equal(cells(cursorRow.slice(0,cursorRow.indexOf(CURSOR_MARKER))),2+(text.split('\n').at(-1).length),'the cursor marker keeps its column');
 }
 editor.setText(Array.from({length:30},(_,i)=>`row ${i}`).join('\n'));
 const scrolled=editor.render(40);
 assert(scrolled[0].includes('↑')&&scrolled[1].startsWith('  row'),`a scrolled editor shows no prompt: ${JSON.stringify(scrolled.slice(0,2))}`);
 const footer=ui[1](fakeTui,theme,{getGitBranch:()=>'main',getExtensionStatuses:()=>new Map([['loomatic-core','2 waits']]),getAvailableProviderCount:()=>2,onBranchChange:()=>()=>{}});
 const plain=t=>t.replace(/\x1b\[[0-9;]*m/g,'');
 await handler('agent_start')({type:'agent_start'},ctx);
 assert.equal(renders,1,'agent_start redraws');
 const wide=footer.render(120).map(plain);
 assert(wide[0].endsWith(' (main) · 2 waits · esc to interrupt'),JSON.stringify(wide[0]));
 assert(wide[1].startsWith('↑1.2k ↓4.8k R92k $0.140 11.9%/1.0M ')&&wide[1].endsWith(' local-provider/google/gemini-4-neon · high'),JSON.stringify(wide[1]));
 for(const width of [20,40,60,80,120])for(const line of footer.render(width))assert(visibleWidth(line)<=width,`footer line wider than ${width}: ${JSON.stringify(line)}`);
 await handler('agent_settled')({type:'agent_settled'},ctx);
 assert(!plain(footer.render(120)[0]).includes('esc to interrupt'));
 await handler('session_shutdown')({type:'session_shutdown',reason:'quit'},ctx);
 footer.dispose();
}finally{fs.rmSync(cwd,{recursive:true,force:true})}

console.log(`pi-render runtime: Shiki ${JSON.parse(fs.readFileSync(path.join(pkg,'node_modules/@shikijs/primitive/package.json'))).version}, node_modules ${Math.round(size/1024)} MB; `+
 `cold start (core + TypeScript grammar + 200 lines) ${Math.round(coldMs)} ms, longest cold slice ${coldSlice.toFixed(1)} ms; `+
 `prompt and two-line footer drawn with Pi's editor; 5,000 lines ${Math.round(bigMs)} ms in background slices (longest ${highlighter.longestSliceMs.toFixed(1)} ms, event-loop gap ${gap.toFixed(1)} ms); `+
 `first use per grammar (ms) ${JSON.stringify(perLanguage)}`);
