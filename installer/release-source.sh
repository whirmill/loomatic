# shellcheck shell=sh
# installer/release-source.sh: the release binary source's shell side (#330 part 2; the installer's own side is
# tools/installer/internal/app/release.go, docs/bootstrap.md "Binary source"), sourced by installer/sync and
# installer/bootstrap only when the release source is chosen (--binary-source release, or the install record names it)
# and the pinned Go is missing. Every name it sets starts with release_.
#
# release_check_tag ROOT: the vX.Y.Z tag ROOT's HEAD carries alone, its Go sources (go.mod, go.sum, internal/, tools/)
# unchanged, untracked files included: a release of another commit is never used.
# release_verified ROOT HOME DATA: the bin directory of the verified install of that tag's release: only the one
# HOME/.local/state/loomatic/release-install (the receipt a verified install writes: `<tag> <platform> <sha256> <dir>`)
# names for that tag and this platform at DATA/installs/github-whirmill-loomatic/<version>, a real directory holding a
# real executable loomatic-sync.
# release_install MISE ROOT HOME DATA (installer/bootstrap): that release installed and verified as the installer does:
# its SHA256SUMS fetched with curl (HTTPS only, at most 30 s and 65536 bytes, at most 3 redirects, each to an HTTPS URL
# on github.com, objects.githubusercontent.com or release-assets.githubusercontent.com), this platform's one line in a
# machine-local mise.lock (url, sha256, provenance = "github-attestations"), then `mise install --locked` with GitHub
# attestation verification forced on (mise 2026.11.8 or newer), and the receipt.
#
# Each sets release_why and returns 1 when it cannot; release_install returns 2 for a release it refuses (a check
# failed: never installed, never replaced by a local build) and 1 for one it cannot have (not published, offline).

release_hosts='github.com objects.githubusercontent.com release-assets.githubusercontent.com'
release_download=https://github.com/whirmill/loomatic/releases/download
release_floor=2026.11.8
release_sums_limit=65536

release_check_tag() {
	release_tag=''
	release_commit=$(git -C "$1" rev-parse --verify --quiet 'HEAD^{commit}' 2>/dev/null) || release_commit=''
	if [ -z "$release_commit" ]; then
		release_why="$1 is not a Git checkout with a commit"
		return 1
	fi
	release_short=$(printf '%s\n' "$release_commit" | cut -c1-12)
	release_tags=$(git -C "$1" tag --points-at HEAD 2>/dev/null |
		grep -E '^v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$')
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
	if ! release_changes=$(GIT_OPTIONAL_LOCKS=0 git -C "$1" status --porcelain --untracked-files=all -- go.mod go.sum \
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
	release_check_tag "$1" && release_check_platform || return 1
	release_dir=$3/installs/github-whirmill-loomatic/${release_tag#v}
	release_receipt=$2/.local/state/loomatic/release-install
	release_line=''
	if [ -f "$release_receipt" ] && ! [ -L "$release_receipt" ] && [ "$(wc -l <"$release_receipt")" -eq 1 ]; then
		IFS= read -r release_line <"$release_receipt" || release_line=''
	fi
	release_digest=${release_line#"$release_tag $release_platform "}
	release_digest=${release_digest%% *}
	case $release_digest in *[!0-9a-f]*) release_digest='' ;; esac
	if [ ${#release_digest} -ne 64 ] || [ "$release_line" != "$release_tag $release_platform $release_digest $release_dir" ]; then
		release_why="no verified install of the release $release_tag is recorded for $release_dir"
		return 1
	fi
	if ! [ -d "$release_dir/bin" ] || [ -L "$release_dir" ] || [ -L "$release_dir/bin" ] ||
		! [ -f "$release_dir/bin/loomatic-sync" ] || [ -L "$release_dir/bin/loomatic-sync" ] ||
		! [ -x "$release_dir/bin/loomatic-sync" ]; then
		release_why="the release $release_tag's install at $release_dir has no loomatic-sync"
		return 1
	fi
	# shellcheck disable=SC2034 # the sourcing script runs its loomatic-sync
	release_bin=$release_dir/bin
}

# release_sha256 FILE: its sha256.
release_sha256() {
	if command -v sha256sum >/dev/null 2>&1; then
		sha256sum <"$1" | cut -c1-64
	elif command -v shasum >/dev/null 2>&1; then
		shasum -a 256 <"$1" | cut -c1-64
	else
		openssl dgst -sha256 -r <"$1" | cut -c1-64
	fi
}

# release_fetch_sums URL FILE: FILE is the body of URL's SHA256SUMS (status 1: unavailable, 2: refused).
release_fetch_sums() {
	release_url=$1
	release_hop=0
	command -v curl >/dev/null 2>&1 || {
		release_why='curl is missing, so its SHA256SUMS cannot be fetched'
		return 1
	}
	while :; do
		rm -f -- "$2"
		if ! release_answer=$(curl --silent --show-error --proto =https --max-time 30 --max-filesize \
			"$release_sums_limit" --output "$2" --write-out '%{http_code} %{redirect_url}' -- "$release_url"); then
			release_why="fetching $release_url failed"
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
	release_resolved=$(cd -P -- "$release_scratch" && pwd) || {
		release_why="cannot resolve $release_scratch"
		return 1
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
	release_bad=$(grep -nvE '^[0-9a-f]{64}  [A-Za-z0-9._-]+$' "$release_sums" | sed -n 1p)
	if [ -n "$release_bad" ]; then
		release_why="its SHA256SUMS line ${release_bad%%:*} is not \`<sha256>  <file>\`"
		return 2
	fi
	release_twice=$(cut -c67- "$release_sums" | LC_ALL=C sort | uniq -d | sed -n 1p)
	if [ -n "$release_twice" ]; then
		release_why="its SHA256SUMS lists $release_twice more than once"
		return 2
	fi
	release_sum=$(grep -E "^[0-9a-f]{64}  $(printf '%s' "$release_asset" | sed 's/\./\\./g')\$" "$release_sums" |
		cut -c1-64)
	if [ -z "$release_sum" ]; then
		release_why="its SHA256SUMS lists no $release_asset"
		return 2
	fi
	release_version_output=$("$release_mise" --version 2>/dev/null) || release_version_output=''
	if ! release_mise_floor "$release_version_output"; then
		release_why="mise '$release_version_output' cannot verify its provenance attestation: mise $release_floor or"
		release_why="$release_why newer verifies it (upgrade mise, or bootstrap with --binary-source source)"
		return 2
	fi
	case $release_platform in
	darwin-arm64) release_lock_platform=macos-arm64 ;;
	linux-amd64) release_lock_platform=linux-x64 ;;
	*) release_lock_platform=$release_platform ;;
	esac
	release_version=${release_tag#v}
	mkdir "$release_resolved/config" "$release_resolved/work" || {
		release_why="cannot create the scratch directories in $release_resolved"
		return 1
	}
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
	release_force=--force
	release_verified "$2" "$3" "$4" && release_force=''
	printf '[bootstrap] Installing github:whirmill/loomatic %s (%s, sha256 %s from its SHA256SUMS, provenance %s)\n' \
		"$release_tag" "$release_asset" "$release_sum" 'attestation verified by mise'
	(
		unset MISE_CONFIG_FILE MISE_ENV MISE_OVERRIDE_CONFIG_FILENAMES MISE_OVERRIDE_TOOL_VERSIONS_FILENAMES \
			MISE_SETTINGS
		cd "$release_resolved/work" && MISE_GLOBAL_CONFIG_FILE=$release_resolved/mise.toml MISE_LOCKED=1 MISE_YES=1 \
			MISE_CONFIG_DIR=$release_resolved/config MISE_SYSTEM_CONFIG_FILE=$release_resolved/config/system.toml \
			MISE_CEILING_PATHS=$release_resolved MISE_GITHUB_ATTESTATIONS=true MISE_GITHUB_GITHUB_ATTESTATIONS=true \
			"$release_mise" install --locked $release_force github:whirmill/loomatic
	) || {
		release_why='mise did not install it (its digest against SHA256SUMS, or its provenance attestation)'
		return 2
	}
	release_dir=$4/installs/github-whirmill-loomatic/$release_version
	if ! [ -d "$release_dir/bin" ] || [ -L "$release_dir/bin" ]; then
		release_why="mise installed no $release_dir/bin"
		return 2
	fi
	release_state=$3/.local/state/loomatic
	mkdir -p -- "$release_state" || {
		release_why="cannot create $release_state"
		return 1
	}
	if ! printf '%s %s %s %s\n' "$release_tag" "$release_platform" "$release_sum" "$release_dir" \
		>"$release_state/.release-install.$$" ||
		! mv -f -- "$release_state/.release-install.$$" "$release_state/release-install"; then
		rm -f -- "$release_state/.release-install.$$"
		release_why="cannot write $release_state/release-install"
		return 1
	fi
}
