// An environment without the lane markers (and, until the cutover, the retired guard's): the Node twin of lane_markers.py
// (its docstring has the why; test_lane_markers.mjs keeps the two equal). A runtime check that builds its own fake
// environment drops LOOMATIC_LANE and every LOOMATIC_LANE_* variable (_SHIMS alone marks an unnamed lane), the
// former DOTFILES_LANE* ones the guard still counts as a lane's (a lane started before the rename), the PATH entries
// holding the lane shim and the hook.loomatic-lane-guard.* and former hook.dotfiles-lane-guard.* Git config pairs, so
// it behaves the same inside and outside a lane.
import fs from 'node:fs';
import path from 'node:path';

export const SHIM_MARKER = 'lane-shim.sh';
export const GUARD_HOOKS = ['hook.loomatic-lane-guard.', 'hook.dotfiles-lane-guard.'];
export const LANE_PREFIXES = ['LOOMATIC_LANE', 'DOTFILES_LANE'];

export const isLaneVariable = key => LANE_PREFIXES.some(prefix => key === prefix || key.startsWith(`${prefix}_`));

const isShimDir = entry => {
	try {
		return fs.statSync(path.join(entry, SHIM_MARKER)).isFile();
	} catch {
		return false;
	}
};

// A copy of ENV without lane variables, shim PATH entries and the guard's Git config pairs.
export function withoutLaneMarkers(environ) {
	const env = Object.fromEntries(Object.entries(environ)
		.filter(([key, value]) => value !== undefined && !isLaneVariable(key)));
	if (env.PATH !== undefined)
		env.PATH = env.PATH.split(path.delimiter).filter(entry => !(entry && isShimDir(entry))).join(path.delimiter);
	// Remove only the injected hook pairs; keep unrelated pairs, renumbered so Git still reads them.
	const countText = env.GIT_CONFIG_COUNT ?? '';
	const count = /^[0-9]+$/.test(countText) ? Number(countText) : -1;
	if (count >= 0 && count <= 1000) {
		const pairs = [];
		for (let index = 0; index < count; index++) {
			const key = env[`GIT_CONFIG_KEY_${index}`];
			const value = env[`GIT_CONFIG_VALUE_${index}`];
			if (key !== undefined && GUARD_HOOKS.some(hook => key.startsWith(hook))) continue;
			pairs.push([key, value]);
		}
		for (const key of Object.keys(env))
			if ((key.startsWith('GIT_CONFIG_KEY_') || key.startsWith('GIT_CONFIG_VALUE_')) && /_[0-9]+$/.test(key))
				delete env[key];
		if (pairs.length) {
			env.GIT_CONFIG_COUNT = String(pairs.length);
			pairs.forEach(([key, value], index) => {
				if (key !== undefined) env[`GIT_CONFIG_KEY_${index}`] = key;
				if (value !== undefined) env[`GIT_CONFIG_VALUE_${index}`] = value;
			});
		} else delete env.GIT_CONFIG_COUNT;
	}
	return env;
}

// Make this process's own environment lane-free (a check that changes process.env for the code it loads).
export function dropLaneMarkers(environ = process.env) {
	const clean = withoutLaneMarkers(environ);
	for (const key of Object.keys(environ)) if (!(key in clean)) delete environ[key];
	Object.assign(environ, clean);
	return environ;
}
