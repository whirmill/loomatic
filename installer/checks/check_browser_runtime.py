#!/usr/bin/env python3
"""Verify installed pinned browser config isolation without launching a browser."""
import tempfile,json,subprocess,os,pathlib,sys
R=pathlib.Path(__file__).resolve().parents[2]
# The configuration browser-session embeds and writes to ~/.local/state/loomatic/browser-session/owned-browser.json
# before an open (tools/helpers/internal/browsersession, a Go command since #308).
CONFIG=R/'tools/helpers/internal/browsersession/owned-browser.json'
def owned_environment(environ,global_root):
 # browser-session's OwnedEnvironment: the pinned resolver merges a global config even with an explicit --config,
 # so the Playwright MCP and test variables and the shared session name are dropped and its config root isolated.
 env={k:v for k,v in environ.items() if not k.startswith(('PLAYWRIGHT_MCP_','PWTEST_')) and k!='PLAYWRIGHT_CLI_SESSION'}
 env['PWTEST_CLI_GLOBAL_CONFIG']=str(global_root);return env
import shutil
if not shutil.which('browser-session'): raise SystemExit('Install the browser-debug component first: python3 installer/sync.py install --yes --components browser-debug')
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
 owned=owned_environment(env,safe)
 code='''const {tools}=require(process.argv[1]); (async()=>{let c=await tools.resolveCLIConfigForCLI(process.argv[2],"adversarial",{browser:"chrome",idleTimeout:600000,config:process.argv[3]},process.env);if(!c.browser.isolated||c.browser.cdpEndpoint||c.browser.remoteEndpoint||c.browser.userDataDir||c.extension||c.browser.initScript||c.browser.initPage||c.timeouts.idle!==600000||c.browser.launchOptions.channel!=="chrome")throw Error("ambient config escaped");console.log(JSON.stringify({isolated:c.browser.isolated,idleTimeout:c.timeouts.idle,channel:c.browser.launchOptions.channel}));})().catch(e=>{console.error(e.message);process.exit(1)});'''
 p=subprocess.run([node_executable,'-e',code,core,str(root/'daemon'),str(CONFIG)],cwd=project,env=owned,text=True,capture_output=True);assert p.returncode==0,p.stderr
 print(p.stdout)
