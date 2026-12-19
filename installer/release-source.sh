# shellcheck shell=sh
# installer/release-source.sh: the release binary source's shell side (#330 part 2; the installer's own side is
# tools/installer/internal/app/release.go, docs/bootstrap.md "Binary source"), sourced by installer/sync and
# installer/bootstrap only when the release source is chosen (--binary-source release, or the install record names it)
# and the pinned Go is missing. Every name it sets starts with release_.
#
# release_check_tag ROOT: the vX.Y.Z tag ROOT's HEAD carries alone (release_tag) and its commit (release_commit), its
# Go sources (go.mod, go.sum, internal/, tools/) unchanged, untracked files included: a release of another commit is
# never used.
# release_verified ROOT HOME DATA: the bin directory of the verified install of that tag's release (release_bin, its
# digest release_digest): only the one HOME/.local/state/loomatic/release-install (the receipt a verified install
# writes: `<tag> <platform> <sha256> <commit> <dir>`, one line of a regular file) names for that tag, this platform and
# the checkout's commit at DATA/installs/github-whirmill-loomatic/<version>, a real directory (no link) holding a real
# executable loomatic-sync.
# release_install MISE ROOT HOME DATA (installer/bootstrap): that release installed and verified as the installer does:
# the public remote's tag checked against the checkout's commit (git ls-remote, no login), its SHA256SUMS fetched with
# curl -q (HTTPS only, at most 30 s and 65536 bytes, at most 3 redirects, each to an HTTPS URL on github.com,
# objects.githubusercontent.com or release-assets.githubusercontent.com), this platform's one line in a machine-local
# mise.lock (url, sha256, provenance = "github-attestations"), then `mise install --locked` in an environment without
# any inherited MISE_* setting, provenance verified at install time (mise 2026.11.8 or newer, each forced setting
# checked with `mise settings get`), and the receipt.
#
# Each sets release_why and returns 1 when it cannot; release_install returns 2 for a release it refuses (a check
# failed: never installed, never replaced by a local build) and 1 for one it cannot have (not published, offline).

release_hosts='github.com objects.githubusercontent.com release-assets.githubusercontent.com'
release_download=https://github.com/whirmill/loomatic/releases/download
release_remote=https://github.com/whirmill/loomatic.git
release_floor=2026.11.8
release_sums_limit=65536
# The settings the install forces on, each `<VARIABLE>:<setting>`.
release_settings='MISE_GITHUB_ATTESTATIONS:github_attestations MISE_GITHUB_GITHUB_ATTESTATIONS:github.github_attestations
MISE_LOCKED_VERIFY_PROVENANCE:locked_verify_provenance MISE_PROVENANCE_API_FAILURES_FATAL:provenance_api_failures_fatal'

# release_strip PATH: PATH with repeated slashes collapsed and no trailing one (/ stays /), as Go's filepath.Clean
# writes it (installer paths have no . or .. segment).
release_strip() {
	release_stripped=$(printf '%s\n' "$1" | sed 's#//*#/#g; s#/$##')
	[ -n "$release_stripped" ] || release_stripped=/
}

# release_git ARGUMENTS...: git on the repository its -C names, never one an inherited GIT_DIR or GIT_WORK_TREE (a git
# hook's) names.
release_git() {
	(
		unset GIT_DIR GIT_WORK_TREE GIT_INDEX_FILE GIT_COMMON_DIR GIT_OBJECT_DIRECTORY GIT_NAMESPACE
		git "$@"
	)
}

release_check_tag() {
	release_tag=''
	release_commit=$(release_git -C "$1" rev-parse --verify --quiet 'HEAD^{commit}' 2>/dev/null) || release_commit=''
	case $release_commit in
	*[!0-9a-f]* | '') release_commit='' ;;
	esac
	if [ ${#release_commit} -ne 40 ] && [ ${#release_commit} -ne 64 ]; then
		release_why="$1 is not a Git checkout with a commit"
		return 1
	fi
	release_short=$(printf '%s\n' "$release_commit" | cut -c1-12)
	release_tags=$(release_git -C "$1" tag --points-at HEAD 2>/dev/null |
		LC_ALL=C grep -E '^v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$')
	case $release_tags in
	'')
		release_why="the checkout's commit $release_short is not a release tag's (vX.Y.Z)"
		return 1
		;;
	*"
"*)
		release_why="the checkout's commit $release_short carries more than one release tag"
		return 1
		;;
	esac
	if ! release_changes=$(GIT_OPTIONAL_LOCKS=0 release_git -C "$1" status --porcelain --untracked-files=all -- go.mod go.sum \
		internal tools 2>/dev/null); then
		release_why="git status failed in $1"
		return 1
	fi
	if [ -n "$release_changes" ]; then
		release_why="the checkout ($release_tags) has local changes in the Go sources (go.mod, go.sum, internal/, tools/)"
		return 1
	fi
	release_tag=$release_tags
}

release_check_platform() {
	case $(uname -s)-$(uname -m) in
	Darwin-arm64) release_platform=darwin-arm64 ;;
	Linux-x86_64 | Linux-amd64) release_platform=linux-amd64 ;;
	Linux-aarch64 | Linux-arm64) release_platform=linux-arm64 ;;
	*)
		release_why="the releases have no $(uname -s)-$(uname -m) archive"
		return 1
		;;
	esac
}

release_verified() {
	release_bin=''
	release_digest=''
	release_check_tag "$1" && release_check_platform || return 1
	release_strip "$3"
	release_dir=$release_stripped/installs/github-whirmill-loomatic/${release_tag#v}
	release_strip "$2"
	release_receipt=$release_stripped/.local/state/loomatic/release-install
	release_line=''
	if [ -f "$release_receipt" ] && ! [ -L "$release_receipt" ] && [ -r "$release_receipt" ] &&
		[ "$(wc -l <"$release_receipt")" -eq 1 ]; then
		IFS= read -r release_line <"$release_receipt" || release_line=''
	fi
	release_digest=${release_line#"$release_tag $release_platform "}
	release_digest=${release_digest%% *}
	case $release_digest in *[!0-9a-f]*) release_digest='' ;; esac
	if [ ${#release_digest} -ne 64 ] ||
		[ "$release_line" != "$release_tag $release_platform $release_digest $release_commit $release_dir" ]; then
		release_digest=''
		release_why="no verified install of the release $release_tag for the commit $release_short is recorded at"
		release_why="$release_why $release_dir"
		return 1
	fi
	if [ -L "$release_dir" ] || ! [ -d "$release_dir" ] || [ -L "$release_dir/bin" ] || ! [ -d "$release_dir/bin" ] ||
		! [ -f "$release_dir/bin/loomatic-sync" ] || [ -L "$release_dir/bin/loomatic-sync" ] ||
		! [ -x "$release_dir/bin/loomatic-sync" ]; then
		release_digest=''
		release_why="the release $release_tag's install at $release_dir has no real loomatic-sync"
		return 1
	fi
	# shellcheck disable=SC2034 # the sourcing script runs its loomatic-sync
	release_bin=$release_dir/bin
}

# release_remote_tag SCRATCH: the public remote's release_tag names release_commit (status 1: unreachable or no such
# tag, 2: another commit). Isolated from every configuration that could rewrite the url or allow another protocol: no
# inherited GIT_* variable (GIT_CONFIG_COUNT, GIT_CONFIG_PARAMETERS, GIT_DIR, ...), no system or global configuration,
# run from a fresh directory in SCRATCH under GIT_CEILING_DIRECTORIES (no repository's .git/config is read).
release_remote_tag() {
	command -v git >/dev/null 2>&1 || {
		release_why="git is missing, so the public remote's $release_tag cannot be checked"
		return 1
	}
	release_ref=refs/tags/$release_tag
	mkdir -p -- "$1/git/work" || {
		release_why="cannot create $1/git/work"
		return 1
	}
	if ! release_listed=$(
		for release_name in $(env | LC_ALL=C sed -n 's/^\(GIT_[A-Za-z0-9_]*\)=.*$/\1/p'); do
			unset "$release_name" 2>/dev/null
		done
		cd "$1/git/work" &&
			GIT_TERMINAL_PROMPT=0 GIT_ASKPASS='' SSH_ASKPASS='' GIT_CONFIG_NOSYSTEM=1 GIT_CONFIG_GLOBAL=/dev/null \
				GIT_CEILING_DIRECTORIES=$1/git LC_ALL=C GIT_HTTP_LOW_SPEED_LIMIT=1 GIT_HTTP_LOW_SPEED_TIME=30 \
				git -c credential.helper= -c protocol.allow=never -c protocol.https.allow=always ls-remote --tags -- \
				"$release_remote" "$release_ref" "$release_ref^{}" 2>/dev/null
	); then
		release_why="the public remote $release_remote cannot be reached (git ls-remote)"
		return 1
	fi
	release_direct=$(printf '%s\n' "$release_listed" | LC_ALL=C awk -F '\t' -v ref="$release_ref" \
		'$2 == ref && $1 ~ /^[0-9a-f]+$/ { print $1 }')
	release_peeled=$(printf '%s\n' "$release_listed" | LC_ALL=C awk -F '\t' -v ref="$release_ref^{}" \
		'$2 == ref && $1 ~ /^[0-9a-f]+$/ { print $1 }')
	release_upstream=${release_peeled:-$release_direct}
	if [ -z "$release_upstream" ]; then
		release_why="the public remote $release_remote has no tag $release_tag"
		return 1
	fi
	if [ "$release_upstream" != "$release_commit" ]; then
		release_why="the public remote's $release_tag is commit $release_upstream, not the checkout's $release_commit"
		return 2
	fi
}

# release_fetch_sums URL FILE: FILE is the body of URL's SHA256SUMS (status 1: unavailable, 2: refused). -q first: no
# ~/.curlrc (it could follow redirects itself or weaken TLS).
release_fetch_sums() {
	release_url=$1
	release_hop=0
	command -v curl >/dev/null 2>&1 || {
		release_why='curl is missing, so its SHA256SUMS cannot be fetched'
		return 1
	}
	while :; do
		rm -f -- "$2"
		release_rc=0
		release_answer=$(curl -q --silent --show-error --proto =https --proto-redir =https --max-time 30 \
			--max-filesize "$release_sums_limit" --output "$2" --write-out '%{http_code} %{redirect_url}' -- \
			"$release_url") || release_rc=$?
		if [ "$release_rc" -eq 63 ]; then
			release_why="its SHA256SUMS is larger than $release_sums_limit bytes"
			return 2
		fi
		if [ "$release_rc" -ne 0 ]; then
			release_why="fetching $release_url failed (curl exit $release_rc)"
			return 1
		fi
		release_http=${release_answer%% *}
		release_redirect=${release_answer#"$release_http"}
		release_redirect=${release_redirect# }
		case $release_http in
		200) break ;;
		301 | 302 | 303 | 307 | 308)
			release_hop=$((release_hop + 1))
			if [ "$release_hop" -gt 3 ]; then
				release_why='its SHA256SUMS redirects more than 3 times'
				return 2
			fi
			release_host=${release_redirect#https://}
			release_host=${release_host%%/*}
			case $release_redirect in https://*) ;; *) release_host='' ;; esac
			case $release_host in *[!A-Za-z0-9.-]* | '') release_host='' ;; esac
			case " $release_hosts " in *" $release_host "*) ;; *) release_host='' ;; esac
			if [ -z "$release_host" ]; then
				release_why="its SHA256SUMS redirects to '$release_redirect', not an HTTPS URL on $(printf '%s' \
					"$release_hosts" | sed 's/ /, /g')"
				return 2
			fi
			release_url=$release_redirect
			;;
		404)
			release_why="it is not published ($release_url is not found)"
			return 1
			;;
		*)
			release_why="fetching $release_url answered HTTP $release_http"
			return 1
			;;
		esac
	done
	if [ "$(wc -c <"$2")" -gt "$release_sums_limit" ]; then
		release_why="its SHA256SUMS is larger than $release_sums_limit bytes"
		return 2
	fi
}

# release_mise_floor VERSION_OUTPUT: mise's --version is release_floor or newer.
release_mise_floor() {
	release_have=$(printf '%s\n' "$1" | sed -n '1s/^\(mise \)\{0,1\}\([0-9][0-9]*\.[0-9][0-9]*\.[0-9][0-9]*\).*$/\2/p')
	[ -n "$release_have" ] || return 1
	release_left=$release_have.
	release_right=$release_floor.
	while [ -n "$release_left" ]; do
		release_a=${release_left%%.*}
		release_b=${release_right%%.*}
		[ "$release_a" -gt "$release_b" ] && return 0
		[ "$release_a" -lt "$release_b" ] && return 1
		release_left=${release_left#*.}
		release_right=${release_right#*.}
	done
	return 0
}

# release_run_mise DATA ARGUMENTS...: mise (release_mise) in the release install's own environment, from the scratch
# work directory: every inherited MISE_* variable unset but the cache and state directories, then the data directory,
# the scratch configuration and the forced settings.
release_run_mise() {
	(
		release_cache=${MISE_CACHE_DIR-}
		release_statedir=${MISE_STATE_DIR-}
		for release_name in $(env | LC_ALL=C sed -n 's/^\(MISE_[A-Za-z0-9_]*\)=.*$/\1/p'); do
			unset "$release_name" 2>/dev/null
		done
		[ -z "$release_cache" ] || MISE_CACHE_DIR=$release_cache
		[ -z "$release_statedir" ] || MISE_STATE_DIR=$release_statedir
		MISE_DATA_DIR=$1
		shift
		MISE_GLOBAL_CONFIG_FILE=$release_resolved/mise.toml
		MISE_CONFIG_DIR=$release_resolved/config
		MISE_SYSTEM_CONFIG_FILE=$release_resolved/config/system.toml
		MISE_CEILING_PATHS=$release_resolved
		MISE_LOCKED=1 MISE_LOCKFILE=true MISE_LOCKED_SCOPES=global MISE_YES=1
		MISE_GITHUB_ATTESTATIONS=true MISE_GITHUB_GITHUB_ATTESTATIONS=true
		MISE_LOCKED_VERIFY_PROVENANCE=true MISE_PROVENANCE_API_FAILURES_FATAL=true
		export MISE_DATA_DIR MISE_GLOBAL_CONFIG_FILE MISE_CONFIG_DIR MISE_SYSTEM_CONFIG_FILE MISE_CEILING_PATHS MISE_LOCKED \
			MISE_LOCKFILE MISE_LOCKED_SCOPES MISE_YES MISE_GITHUB_ATTESTATIONS MISE_GITHUB_GITHUB_ATTESTATIONS \
			MISE_LOCKED_VERIFY_PROVENANCE MISE_PROVENANCE_API_FAILURES_FATAL
		[ -z "${MISE_CACHE_DIR-}" ] || export MISE_CACHE_DIR
		[ -z "${MISE_STATE_DIR-}" ] || export MISE_STATE_DIR
		cd "$release_resolved/work" && "$release_mise" "$@"
	)
}

release_install() {
	release_mise=$1
	release_check_tag "$2" && release_check_platform || return 1
	release_asset=loomatic-$release_tag-$release_platform.tar.gz
	release_scratch=$(mktemp -d "${TMPDIR:-/tmp}/loomatic-release.XXXXXX") || {
		release_why='cannot create a scratch directory'
		return 1
	}
	release_outcome=0
	release_install_in "$@" || release_outcome=$?
	rm -rf -- "$release_scratch"
	return "$release_outcome"
}

release_install_in() {
	release_strip "$4"
	release_data=$release_stripped
	release_strip "$3"
	release_home=$release_stripped
	release_resolved=$(cd -P -- "$release_scratch" && pwd) || {
		release_why="cannot resolve $release_scratch"
		return 1
	}
	release_remote_tag "$release_resolved" || {
		release_fetched=$?
		[ "$release_fetched" -eq 2 ] || release_why="the release $release_tag cannot be had: $release_why"
		return "$release_fetched"
	}
	release_fetch_sums "$release_download/$release_tag/SHA256SUMS" "$release_resolved/SHA256SUMS" || {
		release_fetched=$?
		[ "$release_fetched" -eq 2 ] || release_why="the release $release_tag cannot be had: $release_why"
		return "$release_fetched"
	}
	release_sums=$release_resolved/SHA256SUMS
	if ! [ -s "$release_sums" ]; then
		release_why='its SHA256SUMS is empty'
		return 2
	fi
	release_bad=$(LC_ALL=C grep -nvE '^[0-9a-f]{64}  [A-Za-z0-9._-]+$' "$release_sums" | sed -n 1p)
	if [ -n "$release_bad" ]; then
		release_why="its SHA256SUMS line ${release_bad%%:*} is not \`<sha256>  <file>\`"
		return 2
	fi
	release_twice=$(cut -c67- "$release_sums" | LC_ALL=C sort | uniq -d | sed -n 1p)
	if [ -n "$release_twice" ]; then
		release_why="its SHA256SUMS lists $release_twice more than once"
		return 2
	fi
	release_sum=$(LC_ALL=C grep -E "^[0-9a-f]{64}  $(printf '%s' "$release_asset" | sed 's/\./\\./g')\$" \
		"$release_sums" | cut -c1-64)
	if [ -z "$release_sum" ]; then
		release_why="its SHA256SUMS lists no $release_asset"
		return 2
	fi
	mkdir "$release_resolved/config" "$release_resolved/work" || {
		release_why="cannot create the scratch directories in $release_resolved"
		return 1
	}
	release_version_output=$(release_run_mise "$release_data" --version 2>/dev/null) || release_version_output=''
	if ! release_mise_floor "$release_version_output"; then
		release_why="mise '$release_version_output' cannot verify its provenance attestation: mise $release_floor or"
		release_why="$release_why newer verifies it (upgrade mise, or bootstrap with --binary-source source)"
		return 2
	fi
	for release_setting in $release_settings; do
		release_got=$(release_run_mise "$release_data" settings get "${release_setting#*:}" 2>/dev/null) ||
			release_got=''
		if [ "$release_got" != true ]; then
			release_why="mise does not honor ${release_setting%%:*}=true (its ${release_setting#*:} is '$release_got'), so"
			release_why="$release_why it may skip the provenance attestation: upgrade mise, or bootstrap with"
			release_why="$release_why --binary-source source"
			return 2
		fi
	done
	case $release_platform in
	darwin-arm64) release_lock_platform=macos-arm64 ;;
	linux-amd64) release_lock_platform=linux-x64 ;;
	*) release_lock_platform=$release_platform ;;
	esac
	release_version=${release_tag#v}
	printf '[tools]\n"github:whirmill/loomatic" = "%s"\n' "$release_version" >"$release_resolved/mise.toml"
	cat >"$release_resolved/mise.lock" <<EOF
lockfile_version = 4

[[tools."github:whirmill/loomatic"]]
version = "$release_version"
backend = "github:whirmill/loomatic"
specifiers = ["$release_version"]

[tools."github:whirmill/loomatic"."platforms.$release_lock_platform"]
checksum = "sha256:$release_sum"
url = "$release_download/$release_tag/$release_asset"
provenance = "github-attestations"
EOF
	# Only the very install the receipt vouches for, of this digest, is kept: anything else is reinstalled and verified.
	release_force=--force
	if release_verified "$2" "$release_home" "$release_data" && [ "$release_digest" = "$release_sum" ]; then
		release_force=''
	fi
	printf '[bootstrap] Installing github:whirmill/loomatic %s (%s, sha256 %s from its SHA256SUMS, provenance %s)\n' \
		"$release_tag" "$release_asset" "$release_sum" 'attestation verified by mise'
	release_run_mise "$release_data" install --locked ${release_force:+"$release_force"} github:whirmill/loomatic || {
		release_why='mise did not install it (its digest against SHA256SUMS, or its provenance attestation)'
		return 2
	}
	release_dir=$release_data/installs/github-whirmill-loomatic/$release_version
	if [ -L "$release_dir" ] || ! [ -d "$release_dir" ] || [ -L "$release_dir/bin" ] || ! [ -d "$release_dir/bin" ]; then
		release_why="mise installed no real $release_dir/bin"
		return 2
	fi
	release_state=$release_home/.local/state/loomatic
	if ! mkdir -p -- "$release_state" || [ -L "$release_state" ]; then
		release_why="cannot create $release_state (or it is a symbolic link)"
		return 1
	fi
	release_temp=$(mktemp "$release_state/.release-install.XXXXXX") || {
		release_why="cannot create a file in $release_state"
		return 1
	}
	if ! printf '%s %s %s %s %s\n' "$release_tag" "$release_platform" "$release_sum" "$release_commit" "$release_dir" \
		>"$release_temp" || ! chmod 644 "$release_temp" ||
		! mv -f -- "$release_temp" "$release_state/release-install"; then
		rm -f -- "$release_temp"
		release_why="cannot write $release_state/release-install"
		return 1
	fi
}
