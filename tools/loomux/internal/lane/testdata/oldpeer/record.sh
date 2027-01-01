#!/bin/sh
# Records the old-peer transcripts of #650 (and of #649, with --dir ../oldpeer5: a lane of interface 5): what the lane
# installed from main answers to each request of requests/, run hermetically (an empty temporary home, state and configuration; no multiplexer, no SSH). Not run in CI (CI
# checkouts hold no installed lane, and the tests are hermetic): run it by hand when main's forwarding changes,
# commit responses/ and SOURCE, and name the main commit the lane was installed from.
#
# Usage: record.sh --commit SHA [--dir DIR] [LANE]   (DIR: the transcripts' directory, default this script's; LANE: the
# installed lane, default: the one on PATH)
set -eu

usage() {
	echo "usage: $0 --commit SHA [--dir DIR] [LANE]" >&2
	exit 2
}

commit=""
dir=""
while [ $# -gt 0 ]; do
	case "$1" in
	--commit)
		[ $# -ge 2 ] || usage
		commit="$2"
		shift 2
		;;
	--dir)
		[ $# -ge 2 ] || usage
		dir="$2"
		shift 2
		;;
	-h | --help) usage ;;
	*) break ;;
	esac
done
[ -n "$commit" ] || usage
lane="${1:-$(command -v lane || true)}"
[ -n "$lane" ] && [ -x "$lane" ] || {
	echo "$0: no installed lane (pass its path)" >&2
	exit 1
}
command -v jq >/dev/null || {
	echo "$0: jq is required" >&2
	exit 1
}
here="$(cd "${dir:-$(dirname "$0")}" && pwd)"
scratch="$(mktemp -d)"
trap 'rm -rf "$scratch"' EXIT

for request in "$here"/requests/*.json; do
	name="$(basename "$request" .json)"
	iface="$(jq -r '.interface' "$request")"
	home="$scratch/$name"
	mkdir -p "$home/state" "$home/config"
	jq -c '.envelope' "$request" >"$scratch/envelope"
	set +e
	env -i PATH=/usr/bin:/bin HOME="$home" XDG_STATE_HOME="$home/state" XDG_CONFIG_HOME="$home/config" \
		"$lane" forwarded --interface "$iface" <"$scratch/envelope" >"$scratch/stdout" 2>"$scratch/stderr"
	code=$?
	set -e
	# The temporary home is no part of the answer: it reads HOME wherever it shows.
	jq -n --arg home "$home" --rawfile out "$scratch/stdout" --rawfile err "$scratch/stderr" --argjson code "$code" \
		'{exit: $code, stdout: ($out | split($home) | join("HOME")), stderr: ($err | split($home) | join("HOME"))}' \
		>"$here/responses/$name.json"
	echo "$name: exit $code"
done
sum="$(shasum -a 256 "$lane" | cut -d' ' -f1)"
jq -n --arg commit "$commit" --arg sum "$sum" --arg date "$(date -u +%Y-%m-%d)" \
	'{main_commit: $commit, lane_sha256: $sum, recorded: $date}' >"$here/SOURCE"
