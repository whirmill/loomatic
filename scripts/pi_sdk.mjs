// Resolve the installed SDK without a machine-specific Cellar or Node path.
import fs from 'node:fs';
import path from 'node:path';
import {execFileSync} from 'node:child_process';

// Split a shell command line into words like POSIX sh (and Python's shlex.split,
// which check_machines.py uses on the same line): unquoted, 'single' and "double"
// quoted parts, backslash escapes. The bootstrap shim quotes a path only when it
// needs it (shlex.quote); Homebrew's wrapper always double-quotes.
export function shellWords(line) {
  const words = [];
  let word = null;
  for (let i = 0; i < line.length; i++) {
    const c = line[i];
    if (c === "'") {
      const end = line.indexOf("'", i + 1);
      if (end < 0) throw new Error('unterminated single quote');
      word = (word ?? '') + line.slice(i + 1, end);
      i = end;
    } else if (c === '"') {
      word = word ?? '';
      for (i++; i < line.length && line[i] !== '"'; i++) {
        if (line[i] === '\\' && '"\\$`'.includes(line[i + 1] ?? '')) i++;
        word += line[i];
      }
      if (i >= line.length) throw new Error('unterminated double quote');
    } else if (c === '\\') {
      word = (word ?? '') + (line[++i] ?? '');
    } else if (c === '#' && word === null) {
      break;
    } else if (/\s/.test(c)) {
      if (word !== null) words.push(word);
      word = null;
    } else {
      word = (word ?? '') + c;
    }
  }
  if (word !== null) words.push(word);
  return words;
}

// Absolute paths among the words of the launcher's exec command(s).
function execPaths(head) {
  const paths = [];
  for (const line of head.split('\n')) {
    const at = line.search(/(^|\s)exec\s/);
    if (at < 0) continue;
    try { paths.push(...shellWords(line.slice(at)).slice(1).filter(word => word.startsWith('/'))); } catch {}
  }
  return paths;
}

export function resolvePiSdk() {
  const candidates = [];
  if (process.env.PI_SDK_DIR) candidates.push(process.env.PI_SDK_DIR);
  for (const directory of (process.env.PATH ?? '').split(path.delimiter)) {
    const launcher = path.join(directory, 'pi');
    if (!fs.existsSync(launcher)) continue;
    let executable = fs.realpathSync(launcher);
    // Homebrew and our own nvm shims refer to a second launcher/CLI.
    for (let hop = 0; hop < 3; hop++) {
      const head = fs.readFileSync(executable, 'utf8').slice(0, 4096);
      if (!head.startsWith('#!') || !head.includes('exec ')) break;
      const next = execPaths(head).find(p => fs.existsSync(p) && (p.endsWith('/pi') || p.endsWith('.js')));
      if (!next) break;
      executable = fs.realpathSync(next);
    }
    for (let parent = path.dirname(executable); parent !== path.dirname(parent); parent = path.dirname(parent)) {
      candidates.push(parent);
      candidates.push(path.join(parent, 'libexec/lib/node_modules/@earendil-works/pi-coding-agent'));
    }
  }
  try { candidates.push(path.join(execFileSync('npm', ['root', '-g'], {encoding:'utf8',stdio:['ignore','pipe','ignore']}).trim(), '@earendil-works/pi-coding-agent')); } catch {}
  for (const candidate of candidates) {
    const manifest = path.join(candidate, 'package.json');
    if (!fs.existsSync(manifest)) continue;
    try {
      const pkg = JSON.parse(fs.readFileSync(manifest,'utf8'));
      if (pkg.name === '@earendil-works/pi-coding-agent' && pkg.version === '1.9.1' && fs.existsSync(path.join(candidate,'dist/index.js'))) return candidate;
    } catch {}
  }
  throw new Error('Pi 1.9.1 SDK not found; install the pinned runtime or set PI_SDK_DIR');
}
