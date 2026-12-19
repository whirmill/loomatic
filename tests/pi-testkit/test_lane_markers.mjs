#!/usr/bin/env node
// Hermetic test of lane_markers.mjs and its Python twin lane_markers.py: on a simulated lane environment (its
// variables, a shim directory twice on PATH, guard hook pairs between unrelated Git config pairs) both drop every
// lane marker, keep and renumber the unrelated pairs and agree key for key; dropLaneMarkers cleans an environment in
// place, and the runtime checks that build a fake environment call it (or the Python helper).
import assert from "node:assert/strict";
import { execFileSync } from "node:child_process";
import { mkdirSync, mkdtempSync, readFileSync, realpathSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import path from "node:path";
import { fileURLToPath } from "node:url";
import { dropLaneMarkers, withoutLaneMarkers } from "./lane_markers.mjs";

const here = path.dirname(fileURLToPath(import.meta.url));
const root = path.resolve(here, "../..");
const checks = path.join(root, "installer/checks");
const testkit = path.join(root, "tests/testkit/src");
const base = realpathSync(mkdtempSync(path.join(tmpdir(), "lane-markers-")));
try {
	const shims = path.join(base, "lane-shims");
	mkdirSync(shims);
	writeFileSync(path.join(shims, "lane-shim.sh"), "");
	// A directory merely named like a shim directory, without the marker file, stays.
	const lookalike = path.join(base, "shims");
	mkdirSync(lookalike);
	const caller = {
		PATH: ["/before", shims, "/middle", shims, lookalike, "/after"].join(path.delimiter),
		// Both names of every lane variable (Wave 5 transition) and both hook names.
		LOOMATIC_LANE: "test-lane", LOOMATIC_LANE_ALLOW: "push", LOOMATIC_LANE_SHIMS: shims,
		LOOMATIC_LANE_GENERATION: "4", LOOMATIC_LANE_PYTHON: "/python", LOOMATIC_LANE_SERVICE: "1",
		DOTFILES_LANE: "test-lane", DOTFILES_LANE_ALLOW: "push", DOTFILES_LANE_SHIMS: shims,
		DOTFILES_LANE_GENERATION: "4", DOTFILES_LANE_PYTHON: "/python", DOTFILES_LANE_FUTURE: "x",
		DOTFILES_LANES_NOT_A_MARKER: "kept", LOOMATIC_LANES_NOT_A_MARKER: "kept",
		GIT_CONFIG_COUNT: "5",
		GIT_CONFIG_KEY_0: "user.name", GIT_CONFIG_VALUE_0: "caller",
		GIT_CONFIG_KEY_1: "hook.dotfiles-lane-guard.event", GIT_CONFIG_VALUE_1: "pre-push",
		GIT_CONFIG_KEY_2: "diff.external", GIT_CONFIG_VALUE_2: "/caller/diff",
		GIT_CONFIG_KEY_3: "hook.dotfiles-lane-guard.command", GIT_CONFIG_VALUE_3: "/lane/hook",
		GIT_CONFIG_KEY_4: "hook.loomatic-lane-guard.enabled", GIT_CONFIG_VALUE_4: "true",
		HOME: "/home/example-user", KEEP: "yes",
	};
	const expected = {
		PATH: ["/before", "/middle", lookalike, "/after"].join(path.delimiter),
		DOTFILES_LANES_NOT_A_MARKER: "kept", LOOMATIC_LANES_NOT_A_MARKER: "kept",
		GIT_CONFIG_COUNT: "2",
		GIT_CONFIG_KEY_0: "user.name", GIT_CONFIG_VALUE_0: "caller",
		GIT_CONFIG_KEY_1: "diff.external", GIT_CONFIG_VALUE_1: "/caller/diff",
		HOME: "/home/example-user", KEEP: "yes",
	};
	const sorted = (env) => Object.fromEntries(Object.entries(env).sort(([a], [b]) => a.localeCompare(b)));
	assert.deepEqual(sorted(withoutLaneMarkers(caller)), sorted(expected));
	assert.equal(caller.DOTFILES_LANE, "test-lane", "withoutLaneMarkers returns a copy");

	// Only guard pairs: no Git config pair is left, nor its count.
	const onlyGuard = withoutLaneMarkers({
		GIT_CONFIG_COUNT: "2", GIT_CONFIG_KEY_0: "hook.loomatic-lane-guard.event", GIT_CONFIG_VALUE_0: "pre-push",
		GIT_CONFIG_KEY_1: "hook.dotfiles-lane-guard.event", GIT_CONFIG_VALUE_1: "pre-push",
	});
	assert.deepEqual(onlyGuard, {});
	// A count Git would not read leaves the pairs alone, as the Python helper does.
	const odd = { GIT_CONFIG_COUNT: "x", GIT_CONFIG_KEY_0: "hook.dotfiles-lane-guard.event", GIT_CONFIG_VALUE_0: "y" };
	assert.deepEqual(withoutLaneMarkers(odd), odd);

	// The Python twin agrees key for key on every fixture.
	const python = (env) => JSON.parse(execFileSync("python3", ["-I", "-c",
		"import json, sys; sys.path.insert(0, sys.argv[1]); from lane_markers import without_lane_markers; "
		+ "print(json.dumps(without_lane_markers(json.load(sys.stdin))))", testkit],
	{ input: JSON.stringify(env), encoding: "utf8" }));
	for (const env of [caller, onlyGuard, odd, { PATH: shims }, {}])
		assert.deepEqual(sorted(python(env)), sorted(withoutLaneMarkers(env)), JSON.stringify(env));

	// In place, on an environment object such as process.env.
	const live = { ...caller };
	assert.equal(dropLaneMarkers(live), live);
	assert.deepEqual(sorted(live), sorted(expected));

	// The runtime checks that build a fake environment drop the markers before building it.
	const source = (name, directory = checks) => readFileSync(path.join(directory, name), "utf8");
	for (const name of ["check_pi_packages.mjs", "check_pi_engram_extension.mjs"])
		assert.match(source(name), /^dropLaneMarkers\(\);$/m, `${name} drops the lane markers`);
	// check_worktrunk_runtime.py is the installer's Go probe since #311 (its WithoutLaneMarkers, tested in Go).
	assert.match(source("worktrunk.go", path.join(root, "tools/installer/internal/checks")),
		/env := append\(WithoutLaneMarkers\(deps\.environ\(\)\),/);
	assert.match(source("environment.py", path.join(testkit, "loomatic_testkit")), /env = without_lane_markers\(env\)/,
		"hermetic_env reuses the helper");
} finally {
	rmSync(base, { recursive: true, force: true });
}
console.log("test_lane_markers: ok");
