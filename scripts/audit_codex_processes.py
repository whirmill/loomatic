#!/usr/bin/env python3
"""Read-only tool-process census. Never infer abandonment from age or sleep."""
import collections
import json
import subprocess
from pathlib import Path


def classify(args):
    if not args or Path(args.split(None, 1)[0]).name in {"bash", "zsh", "sh", "fish", "ps", "rg"}:
        return None
    return next((name for token, name in [
        ('watchdog/main.js', 'chrome-devtools-watchdog'),
        ('chrome-devtools-mcp', 'chrome-devtools'),
        ('@aikidosec/mcp', 'aikido'), ('aikido-mcp', 'aikido'),
        ('cua-repl.mjs', 'cua-repl'), ('node_repl', 'node-repl'),
        ('./server.mjs', 'plugin-server'),
        ('cliDaemon.js', 'playwright-cli-daemon'),
        ('dashboardApp.js', 'playwright-cli-dashboard'),
        ('playwright-cli', 'playwright-cli'),
    ] if token in args), None)


def main():
    raw = subprocess.check_output(['ps', '-axww', '-o', 'pid=,ppid=,rss=,etime=,state=,args='], text=True)
    rows = []
    for line in raw.splitlines():
        fields = line.split(None, 5)
        if len(fields) != 6:
            continue
        pid, parent, rss, elapsed, state, args = fields
        family = classify(args)
        if family:
            rows.append(dict(pid=int(pid), ppid=int(parent), rss_kib=int(rss), elapsed=elapsed, state=state, family=family))
    groups = collections.defaultdict(lambda: dict(count=0, rss_kib=0))
    for row in rows:
        groups[row['family']]['count'] += 1
        groups[row['family']]['rss_kib'] += row['rss_kib']
    print(json.dumps(dict(note='Heuristic census; RSS may double-count shared pages. Age, PPID=1 and sleep do not establish abandonment or safe cleanup. No argv or environment is emitted.', groups=dict(groups), processes=rows), indent=2))


if __name__ == '__main__':
    main()
