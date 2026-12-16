#!/usr/bin/env python3
"""Verify installed pinned browser config isolation without launching a browser."""
import importlib.util,tempfile,json,subprocess,os,pathlib,sys
R=pathlib.Path(__file__).resolve().parents[2];H=R/'skills/browser-debug/scripts/browser_session.py'
spec=importlib.util.spec_from_file_location('helper',H);m=importlib.util.module_from_spec(spec);sys.modules['helper']=m;spec.loader.exec_module(m)
import shutil
cli=shutil.which('playwright-cli')
if not cli: raise SystemExit('Install the browser-debug component first: python3 installer/sync.py install --yes --components browser-debug')
assert subprocess.check_output([cli,'--version'],text=True).strip()=='0.1.25', 'Verify adapter compatibility before upgrading the CLI'
node_executable = shutil.which("node")
entry = pathlib.Path(cli).resolve()
sys.path.insert(0, str(R / 'installer/lib/loomatic_installer'))  # the installer's engine (#174)
from loomatic_paths import is_managed_shim
if is_managed_shim(entry.read_text(), 'browser'):
 import shlex
 tokens = shlex.split(entry.read_text().splitlines()[-1])
 node_executable = tokens[1]
 entry = pathlib.Path(tokens[2])
if not node_executable: raise SystemExit('Node executable is unavailable; install the browser-debug component first')
# playwright-core as Node resolves it from the CLI: nested (npm) or beside it (mise's aube layout).
core=next((str(d/'node_modules/playwright-core/lib/coreBundle.js') for d in entry.parents if (d/'node_modules/playwright-core/lib/coreBundle.js').is_file()),None)
if not core: raise SystemExit(f'playwright-core is not resolvable from {entry}')
with tempfile.TemporaryDirectory() as raw:
 root=pathlib.Path(raw);project=root/'project';project.mkdir();unsafe=root/'global';safe=root/'safe';safe.mkdir()
 bad={'browser':{'cdpEndpoint':'http://127.0.0.1:54321','userDataDir':'/tmp/not-owned'},'extension':True}
 for d in (project,unsafe):
  (d/'.playwright').mkdir(parents=True);(d/'.playwright/cli.config.json').write_text(json.dumps(bad))
 env=dict(os.environ);env.update(PLAYWRIGHT_MCP_CDP_ENDPOINT='http://127.0.0.1:54322',PLAYWRIGHT_MCP_USER_DATA_DIR='/tmp/not-owned',PWTEST_CLI_GLOBAL_CONFIG=str(unsafe))
 original=os.environ.copy()
 try:
  os.environ.update(env);owned=m.owned_environment(safe)
 finally:os.environ.clear();os.environ.update(original)
 code='''const {tools}=require(process.argv[1]); (async()=>{let c=await tools.resolveCLIConfigForCLI(process.argv[2],"adversarial",{browser:"chrome",idleTimeout:600000,config:process.argv[3]},process.env);if(!c.browser.isolated||c.browser.cdpEndpoint||c.browser.remoteEndpoint||c.browser.userDataDir||c.extension||c.browser.initScript||c.browser.initPage||c.timeouts.idle!==600000||c.browser.launchOptions.channel!=="chrome")throw Error("ambient config escaped");console.log(JSON.stringify({isolated:c.browser.isolated,idleTimeout:c.timeouts.idle,channel:c.browser.launchOptions.channel}));})().catch(e=>{console.error(e.message);process.exit(1)});'''
 p=subprocess.run([node_executable,'-e',code,core,str(root/'daemon'),str(H.with_name('owned-browser.json'))],cwd=project,env=owned,text=True,capture_output=True);assert p.returncode==0,p.stderr
 print(p.stdout)
