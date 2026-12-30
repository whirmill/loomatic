# Powerlevel10k — each segment a rounded chip, tinted as the Tern terminal's "Tern" preset does
# (github.com/stencil-hq/tern, MIT), on the Rex theme Merino Dark (#543).
#
# The colours are fixed hex, for Merino Dark only: background #0d1117, text #e6edf3,
#   red #ff7b72  green #3fb950  yellow #d29922  blue #58a6ff  magenta #bc8cff  cyan #39c5cf
# The rule that gives a chip its two colours from one tone:
#   block = the tone mixed 14% into the background (each channel: tone*0.14 + background*0.86, rounded);
#   text  = the tone, or, while it is under 4.5:1 (WCAG contrast) on the block, the tone mixed with the text
#           colour, 10% more of it at each step.
# Dim text (#8f959b) is the text colour mixed 60% into the background; the directory's parents are a little lighter
# (#9aa0a6), to reach 4.5:1 on their chip.
# tests/dotfiles/zsh_prompt_chips_test.go holds the tones and applies the rule: for another theme or tone, change
# it there, run the test and copy the pairs it reports into the _p10k_chip lines below.

'builtin' 'local' '-a' 'p10k_config_opts'
[[ ! -o 'aliases'         ]] || p10k_config_opts+=('aliases')
[[ ! -o 'sh_glob'         ]] || p10k_config_opts+=('sh_glob')
[[ ! -o 'no_brace_expand' ]] || p10k_config_opts+=('no_brace_expand')
'builtin' 'setopt' 'no_aliases' 'no_sh_glob' 'brace_expand'

() {
  emulate -L zsh -o extended_glob
  unset -m '(POWERLEVEL9K_*|DEFAULT_USER)~POWERLEVEL9K_GITSTATUS_DIR'

  local full_tty=0
  if [[ -o interactive && -t 0 && -t 1 && "${TERM:-}" != "dumb" ]]; then
    full_tty=1
  fi

  [[ $ZSH_VERSION == (5.<1->*|<6->.*) ]] || return

  # Hex colours need truecolor; elsewhere zsh maps them to the nearest of the 256.
  [[ $COLORTERM == (24bit|truecolor) ]] || zmodload zsh/nearcolor 2>/dev/null

  # ------------------------ LAYOUT ------------------------
  typeset -g POWERLEVEL9K_LEFT_PROMPT_ELEMENTS=(
    # Line 1
    os_icon
    dir
    vcs
    # Line 2
    newline
    prompt_char
  )

  typeset -g POWERLEVEL9K_RIGHT_PROMPT_ELEMENTS=(
    # Line 1
    status
    command_execution_time
    mise                    # project-pinned tool versions (prompt_mise, below)
    background_jobs
    direnv
    virtualenv
    anaconda
    nodeenv
    # node_version
    # go_version
    # rust_version
    # dotnet_version
    # php_version
    # laravel_version
    # java_version
    # package
    haskell_stack
    kubecontext
    terraform
    # terraform_version
    aws
    aws_eb_env
    azure
    gcloud
    google_app_cred
    toolbox
    context
    nordvpn
    ranger
    nnn
    lf
    xplr
    vim_shell
    midnight_commander
    nix_shell
    chezmoi_shell
    # vi_mode
    # vpn_ip
    # load
    # disk_usage
    # ram
    # swap
    todo
    timewarrior
    taskwarrior
    per_directory_history
    # cpu_arch
    time
    # Line 2
    newline
    # ip
    # public_ip
    # proxy
    # battery
    # wifi
    # example
  )

  if (( ! full_tty )); then
    POWERLEVEL9K_RIGHT_PROMPT_ELEMENTS=(${POWERLEVEL9K_RIGHT_PROMPT_ELEMENTS:#background_jobs})
  fi

  # ------------------------ STYLE / SEPARATORS ------------------------
  typeset -g POWERLEVEL9K_MODE=nerdfont-v3
  typeset -g POWERLEVEL9K_ICON_PADDING=none
  # icon first on both sides
  typeset -g POWERLEVEL9K_ICON_BEFORE_CONTENT=true
  typeset -g POWERLEVEL9K_PROMPT_ADD_NEWLINE=true

  # No frame, blank gap
  typeset -g POWERLEVEL9K_MULTILINE_FIRST_PROMPT_PREFIX=
  typeset -g POWERLEVEL9K_MULTILINE_NEWLINE_PROMPT_PREFIX=
  typeset -g POWERLEVEL9K_MULTILINE_FIRST_PROMPT_SUFFIX=
  typeset -g POWERLEVEL9K_MULTILINE_NEWLINE_PROMPT_SUFFIX=
  typeset -g POWERLEVEL9K_MULTILINE_LAST_PROMPT_SUFFIX=
  typeset -g POWERLEVEL9K_MULTILINE_FIRST_PROMPT_GAP_CHAR=' '
  typeset -g POWERLEVEL9K_MULTILINE_FIRST_PROMPT_GAP_BACKGROUND=
  typeset -g POWERLEVEL9K_MULTILINE_NEWLINE_PROMPT_GAP_BACKGROUND=
  typeset -g POWERLEVEL9K_MULTILINE_FIRST_PROMPT_GAP_FOREGROUND=
  typeset -g POWERLEVEL9K_EMPTY_LINE_LEFT_PROMPT_FIRST_SEGMENT_END_SYMBOL='%{%}'
  typeset -g POWERLEVEL9K_EMPTY_LINE_RIGHT_PROMPT_FIRST_SEGMENT_START_SYMBOL='%{%}'

  # Wrap: when line 1 does not fit, p10k drops its right side (_p9k__m, the free columns, is negative). This prints
  # that same right side left-aligned on a line of its own, above the prompt character. p10k expands this parameter
  # unescaped at each prompt, so it follows a resize and a chip that appears while typing. It reads three private
  # p10k names: _p9k__m, _p9k__rprompt (line 1's rendered right side) and _p9k__1 (unset while line 1 is shown).
  # Fail-safe: if p10k renames them this prints nothing (under nounset too), and the right side is dropped as p10k
  # does by itself. Nor does it print a right side of no visible width (%1(l.1.0), p10k's own test): p10k's is never
  # empty, and would leave a blank line.
  # It relies on this layout: two lines, dir on the first.
  typeset -g POWERLEVEL9K_MULTILINE_LAST_PROMPT_PREFIX='${_p9k__1-${${$((${_p9k__m:-0}<0)):#0}:+${${${(%):-${_p9k__rprompt-}%1(l.1.0)}[-1]:#0}:+${_p9k__rprompt-}%b%k%f\n}}}'

  # Chips a column apart: the separators are one plain space, and each chip brings its own caps (_p10k_chip)
  typeset -g POWERLEVEL9K_{LEFT,RIGHT}_{SEGMENT,SUBSEGMENT}_SEPARATOR='%k '
  typeset -g POWERLEVEL9K_{LEFT,RIGHT}_{LEFT,RIGHT}_WHITESPACE=
  typeset -g POWERLEVEL9K_{LEFT,RIGHT}_MIDDLE_WHITESPACE=' '
  typeset -g POWERLEVEL9K_{LEFT,RIGHT}_PROMPT_FIRST_SEGMENT_START_SYMBOL=
  typeset -g POWERLEVEL9K_{LEFT,RIGHT}_PROMPT_LAST_SEGMENT_END_SYMBOL='%k'
  typeset -g POWERLEVEL9K_EMPTY_LINE_LEFT_PROMPT_LAST_SEGMENT_END_SYMBOL=

  # ------------------------ CHIP COLOURS (Merino Dark; the rule is in the header) ------------------------
  # _p10k_chip BLOCK TEXT SEGMENT[_STATE]...: a rounded chip (caps U+E0B6 and U+E0B4, no space inside them).
  function _p10k_chip() {
    local block=$1 text=$2 name
    shift 2
    for name; do
      typeset -g POWERLEVEL9K_${name}_BACKGROUND=$block
      typeset -g POWERLEVEL9K_${name}_{FOREGROUND,VISUAL_IDENTIFIER_COLOR}=$text
      typeset -g POWERLEVEL9K_${name}_PREFIX="%k%F{$block}\uE0B6%K{$block}%F{$text}"
      typeset -g POWERLEVEL9K_${name}_SUFFIX="%k%F{$block}\uE0B4"
    done
  }
  local dim='#8f959b'
  # A segment given no colour here is plain text, not a black block.
  typeset -g POWERLEVEL9K_BACKGROUND=

  # neutral (text)
  _p10k_chip '#2b3036' '#e6edf3' OS_ICON DIR TODO TIMEWARRIOR
  # red
  _p10k_chip '#2f2024' '#ff7b72' STATUS_{ERROR,ERROR_SIGNAL,ERROR_PIPE} VCS_CONFLICTED CONTEXT_ROOT
  # green
  _p10k_chip '#14291f' '#3fb950' STATUS_{OK,OK_PIPE} VCS_CLEAN NODEENV AWS_EB_ENV VIM_SHELL
  # yellow
  _p10k_chip '#292419' '#d29922' VCS_{UNTRACKED,MODIFIED} COMMAND_EXECUTION_TIME DIRENV HASKELL_STACK TOOLBOX \
    MIDNIGHT_COMMANDER RANGER PER_DIRECTORY_HISTORY_GLOBAL
  # blue
  _p10k_chip '#182637' '#58a6ff' AZURE GCLOUD GOOGLE_APP_CRED VIRTUALENV ANACONDA NIX_SHELL CHEZMOI_SHELL \
    NORDVPN
  # magenta
  _p10k_chip '#262237' '#bc8cff' KUBECONTEXT PER_DIRECTORY_HISTORY_LOCAL
  # cyan; MISE is a mise tool without a colour of its own below
  _p10k_chip '#132a31' '#39c5cf' BACKGROUND_JOBS NNN LF XPLR TASKWARRIOR MISE
  # tan #d7af87
  _p10k_chip '#292727' '#d7af87' CONTEXT
  # dim; MISE_MISSING is a pinned mise tool that is not installed
  _p10k_chip '#1f2329' $dim VCS_LOADING MISE_MISSING
  # AWS's orange
  _p10k_chip '#2f2414' '#ff9900' AWS

  # mise's tools, each in its technology's colour (the tone, before the rule, on the right)
  _p10k_chip '#18251f' '#5fa04e' MISE_NODE       # 5fa04e
  _p10k_chip '#2f2c1c' '#ffd43b' MISE_PYTHON     # ffd43b
  _p10k_chip '#28161a' '#d46c68' MISE_RUBY       # cc342d
  _p10k_chip '#0b2732' '#00add8' MISE_GO         # 00add8
  _p10k_chip '#2a2626' '#dea584' MISE_RUST       # dea584
  _p10k_chip '#2c2214' '#ed8b00' MISE_JAVA       # ed8b00
  _p10k_chip '#2b3036' '#e6edf3' MISE_DENO       # e6edf3
  _p10k_chip '#2e3033' '#fbf0df' MISE_BUN        # fbf0df
  _p10k_chip '#1c202d' '#8286ba' MISE_PHP        # 777bb4
  _p10k_chip '#172531' '#51a0cf' MISE_LUA        # 51a0cf
  _p10k_chip '#0b242f' '#0298c3' MISE_PERL       # 0298c3
  _p10k_chip '#22202d' '#a27cb5' MISE_ELIXIR     # a27cb5
  _p10k_chip '#2b1823' '#e15579' MISE_ERLANG     # e0446b
  _p10k_chip '#2a161a' '#de5756' MISE_SCALA      # dc322f
  _p10k_chip '#2d1a1c' '#f05138' MISE_SWIFT      # f05138
  _p10k_chip '#201b2d' '#a576bf' MISE_JULIA      # 9558b2
  _p10k_chip '#1f2031' '#8f7fd0' MISE_HASKELL    # 8f7fd0
  _p10k_chip '#222033' '#a27de0' MISE_TERRAFORM TERRAFORM  # a27de0
  _p10k_chip '#1f1e35' '#9479f0' MISE_DOTNET     # 8b6cf0
  _p10k_chip '#142636' '#42a5f5' MISE_FLUTTER    # 42a5f5
  _p10k_chip '#27121b' '#d36e82' MISE_MAVEN      # c71a36
  unfunction _p10k_chip

  # ------------------------ SEGMENTS ------------------------
  # dir — the parents dim, the anchors (the last directory, and those holding a marker below) bold
  typeset -g POWERLEVEL9K_DIR_{FOREGROUND,SHORTENED_FOREGROUND}='#9aa0a6'
  typeset -g POWERLEVEL9K_DIR_ANCHOR_FOREGROUND='#e6edf3'
  typeset -g POWERLEVEL9K_SHORTEN_STRATEGY=truncate_to_unique
  typeset -g POWERLEVEL9K_SHORTEN_DELIMITER='…'
  typeset -g POWERLEVEL9K_DIR_ANCHOR_BOLD=true
  local anchor_files=(
    .bzr .citc .git .hg .node-version .python-version .go-version .ruby-version .lua-version .java-version .perl-version .php-version
    .tool-versions mise.toml .mise.toml .shorten_folder_marker .svn .terraform
    CVS Cargo.toml composer.json go.mod package.json stack.yaml
  )
  typeset -g POWERLEVEL9K_SHORTEN_FOLDER_MARKER="(${(j:|:)anchor_files})"
  typeset -g POWERLEVEL9K_DIR_TRUNCATE_BEFORE_MARKER=false
  typeset -g POWERLEVEL9K_SHORTEN_DIR_LENGTH=1
  typeset -g POWERLEVEL9K_DIR_MAX_LENGTH=40
  typeset -g POWERLEVEL9K_DIR_MIN_COMMAND_COLUMNS=40
  typeset -g POWERLEVEL9K_DIR_MIN_COMMAND_COLUMNS_PCT=50
  typeset -g POWERLEVEL9K_DIR_HYPERLINK=false
  typeset -g POWERLEVEL9K_DIR_SHOW_WRITABLE=v3

  # VCS — STANDARD p10k format (compact) → no custom formatter
  typeset -g POWERLEVEL9K_VCS_DISABLE_GITSTATUS_FORMATTING=false
  typeset -g POWERLEVEL9K_DISABLE_GITSTATUS=$(( ! full_tty ))
  typeset -g POWERLEVEL9K_VCS_BACKENDS=(git)
  typeset -g POWERLEVEL9K_VCS_BRANCH_ICON='\uF126 '
  typeset -g POWERLEVEL9K_VCS_UNTRACKED_ICON='?'
  # p10k has no conflicted state by default: the chip would stay green or yellow
  typeset -g POWERLEVEL9K_VCS_CONFLICTED_STATE=true
  # " | merge", " | rebase": p10k's default is the terminal's red
  typeset -g POWERLEVEL9K_VCS_ACTIONFORMAT_FOREGROUND='#ff7b72'
  # counters always enabled
  typeset -g POWERLEVEL9K_VCS_{STAGED,UNSTAGED,UNTRACKED,CONFLICTED,COMMITS_AHEAD,COMMITS_BEHIND}_MAX_NUM=-1

  # prompt_char — plain text; visual and overwrite modes keep p10k's own symbols
  typeset -g POWERLEVEL9K_PROMPT_CHAR_BACKGROUND=
  typeset -g POWERLEVEL9K_PROMPT_CHAR_OK_{VIINS,VICMD,VIVIS,VIOWR}_FOREGROUND='#3fb950'
  typeset -g POWERLEVEL9K_PROMPT_CHAR_ERROR_{VIINS,VICMD,VIVIS,VIOWR}_FOREGROUND='#ff7b72'
  typeset -g POWERLEVEL9K_PROMPT_CHAR_{OK,ERROR}_VIINS_CONTENT_EXPANSION='%B❯%b'
  typeset -g POWERLEVEL9K_PROMPT_CHAR_{OK,ERROR}_VICMD_CONTENT_EXPANSION='%B❮%b'
  typeset -g POWERLEVEL9K_PROMPT_CHAR_OVERWRITE_STATE=true
  typeset -g POWERLEVEL9K_PROMPT_CHAR_LEFT_PROMPT_LAST_SEGMENT_END_SYMBOL=
  typeset -g POWERLEVEL9K_PROMPT_CHAR_LEFT_PROMPT_FIRST_SEGMENT_START_SYMBOL=
  typeset -g POWERLEVEL9K_PROMPT_CHAR_LEFT_{LEFT,RIGHT}_WHITESPACE=

  # status / execution time / time — compact (no “took”, “at”)
  typeset -g POWERLEVEL9K_STATUS_EXTENDED_STATES=true
  typeset -g POWERLEVEL9K_STATUS_OK=false
  typeset -g POWERLEVEL9K_STATUS_ERROR=true
  # A signal by its short name (INT, TERM, KILL), not SIGINT(2)
  typeset -g POWERLEVEL9K_STATUS_VERBOSE_SIGNAME=false
  # nf-md-close_thick for an exit code and a pipe's (p10k's ↵ is not in the font), nf-md-flash for a signal
  typeset -g POWERLEVEL9K_CARRIAGE_RETURN_ICON='\U000F1398'
  typeset -g POWERLEVEL9K_STATUS_ERROR_SIGNAL_CARRIAGE_RETURN_ICON='\U000F0241'

  typeset -g POWERLEVEL9K_COMMAND_EXECUTION_TIME_THRESHOLD=3
  typeset -g POWERLEVEL9K_COMMAND_EXECUTION_TIME_PRECISION=0
  typeset -g POWERLEVEL9K_COMMAND_EXECUTION_TIME_FORMAT='d h m s'

  # time — dim text with its clock icon, no chip
  typeset -g POWERLEVEL9K_TIME_BACKGROUND=
  typeset -g POWERLEVEL9K_TIME_{FOREGROUND,VISUAL_IDENTIFIER_COLOR}=$dim
  typeset -g POWERLEVEL9K_TIME_FORMAT='%D{%H:%M:%S}'
  # a past prompt keeps the time its command was launched
  typeset -g POWERLEVEL9K_TIME_UPDATE_ON_COMMAND=true
  typeset -g POWERLEVEL9K_TIME_PREFIX=''

  # compact context
  typeset -g POWERLEVEL9K_CONTEXT_ROOT_TEMPLATE='%B%n@%m'
  typeset -g POWERLEVEL9K_CONTEXT_{REMOTE,REMOTE_SUDO}_TEMPLATE='%n@%m'
  typeset -g POWERLEVEL9K_CONTEXT_TEMPLATE='%n@%m'
  typeset -g POWERLEVEL9K_CONTEXT_{DEFAULT,SUDO}_{CONTENT,VISUAL_IDENTIFIER}_EXPANSION=

  # cloud chips: only while typing a command that uses them (p10k's wizard lists, with argocd and kustomize)
  typeset -g POWERLEVEL9K_KUBECONTEXT_SHOW_ON_COMMAND='kubectl|helm|kubens|kubectx|oc|istioctl|kogito|k9s|helmfile|flux|fluxctl|stern|kubeseal|skaffold|kubent|kubecolor|cmctl|sparkctl|argocd|kustomize'
  # GKE and EKS contexts by their cluster's name, any other by its own; a namespace other than default (or the context's
  # name) after a slash, as p10k shows it (KUBECONTEXT_SHORTEN would drop the namespace)
  typeset -g POWERLEVEL9K_KUBECONTEXT_CONTENT_EXPANSION='${P9K_KUBECONTEXT_CLOUD_CLUSTER:-${P9K_KUBECONTEXT_NAME}}${${:-/$P9K_KUBECONTEXT_NAMESPACE}:#/(default|$P9K_KUBECONTEXT_NAME)}'
  typeset -g POWERLEVEL9K_AWS_SHOW_ON_COMMAND='aws|awless|cdk|terraform|tofu|pulumi|terragrunt'
  typeset -g POWERLEVEL9K_AZURE_SHOW_ON_COMMAND='az|terraform|tofu|pulumi|terragrunt'
  typeset -g POWERLEVEL9K_GCLOUD_SHOW_ON_COMMAND='gcloud|gcs|gsutil'
  typeset -g POWERLEVEL9K_GOOGLE_APP_CRED_SHOW_ON_COMMAND='terraform|tofu|pulumi|terragrunt'

  # mise — one chip per tool version that a project's mise configuration pins (any but the global configuration,
  # the same in every directory). mise runs (~20 ms) only when the directory or __MISE_SESSION changes: mise's own
  # hook, which runs before the prompt, changes it when a configuration file is created, edited or removed and when a
  # tool is installed. In a shell without that hook mise runs at each prompt. Without mise, or with one older than
  # 2026.11 (no --no-global), the segment is absent.
  # The tools with an icon <TOOL>_ICON, p10k's or set below; any other shows its own name (uv, my-tool), not its state.
  typeset -ga _prompt_mise_icons=(NODE PYTHON RUBY GO RUST JAVA DENO BUN PHP LUA PERL ELIXIR ERLANG SCALA SWIFT JULIA
    HASKELL TERRAFORM DOTNET FLUTTER MAVEN GRADLE KOTLIN PNPM YARN HELM KUBECTL)
  typeset -g POWERLEVEL9K_NODE_ICON='\uE718' POWERLEVEL9K_RUBY_ICON='\uE739' POWERLEVEL9K_TERRAFORM_ICON='\U000F1062'
  typeset -g POWERLEVEL9K_DENO_ICON='\uE7C0' POWERLEVEL9K_BUN_ICON='\uE76F' POWERLEVEL9K_MAVEN_ICON='\uE82C'
  typeset -g POWERLEVEL9K_GRADLE_ICON='\uE7F2' POWERLEVEL9K_KOTLIN_ICON='\uE81B' POWERLEVEL9K_PNPM_ICON='\uE865'
  typeset -g POWERLEVEL9K_YARN_ICON='\uE8EC' POWERLEVEL9K_HELM_ICON='\uE7FB' POWERLEVEL9K_KUBECTL_ICON='\U000F10FE'
  # nf-dev-flutter in place of p10k's letter F (the flutter segment and mise's), nf-md-checkbox_marked_outline for todo (☑
  # is not in the font)
  typeset -g POWERLEVEL9K_FLUTTER_ICON='\uE7DD' POWERLEVEL9K_TODO_ICON='\U000F0135'
  typeset -g _prompt_mise_key= _prompt_mise_tools=
  function prompt_mise() {
    emulate -L zsh -o extended_glob
    (( ${+commands[mise]} )) || return 0
    local key="$PWD|$__MISE_SESSION" line state
    if [[ -z $__MISE_SESSION || $key != "$_prompt_mise_key" ]]; then
      # Offline: a prompt never waits for a version lookup. Columns: tool, version, then what is not shown.
      _prompt_mise_tools="$(MISE_OFFLINE=1 NO_COLOR=1 command mise ls --current --no-global --no-truncate 2>/dev/null)"
      _prompt_mise_key=$key
    fi
    local -a row
    local chip
    for line in ${(f)_prompt_mise_tools}; do
      row=(${=line})
      (( $#row >= 2 )) || continue
      # aqua:astral-sh/uv is UV: a state is part of a parameter's name, and p10k wants it to start with a letter
      state=${${(U)row[1]##*[:/]}//[^A-Z0-9]/_}
      # A pinned version mise has not installed is dim (MISE_MISSING), with its icon or name as any other
      chip=$state
      [[ $row[3] == '(missing)' ]] && chip=MISSING
      if (( ${_prompt_mise_icons[(Ie)$state]} )); then
        p10k segment -s $chip -r -i ${state}_ICON -t "${row[2]//\%/%%}"
      else
        p10k segment -s ${chip/#(#b)([^A-Z])/X$match[1]} -t "${${row[1]##*[:/]}//\%/%%} ${row[2]//\%/%%}"
      fi
    done
  }

  # ------------------------ RUNTIME VERSIONS (off, see the list; plain text, no chip) ------------------------
  typeset -g POWERLEVEL9K_NODE_VERSION_BACKGROUND=
  typeset -g POWERLEVEL9K_NODE_VERSION_FOREGROUND=70
  typeset -g POWERLEVEL9K_NODE_VERSION_PROJECT_ONLY=true

  typeset -g POWERLEVEL9K_GO_VERSION_BACKGROUND=
  typeset -g POWERLEVEL9K_GO_VERSION_FOREGROUND=37
  typeset -g POWERLEVEL9K_GO_VERSION_PROJECT_ONLY=true

  typeset -g POWERLEVEL9K_RUST_VERSION_BACKGROUND=
  typeset -g POWERLEVEL9K_RUST_VERSION_FOREGROUND=208
  typeset -g POWERLEVEL9K_RUST_VERSION_PROJECT_ONLY=true

  typeset -g POWERLEVEL9K_DOTNET_VERSION_BACKGROUND=
  typeset -g POWERLEVEL9K_DOTNET_VERSION_FOREGROUND=134
  typeset -g POWERLEVEL9K_DOTNET_VERSION_PROJECT_ONLY=true

  typeset -g POWERLEVEL9K_PHP_VERSION_BACKGROUND=
  typeset -g POWERLEVEL9K_PHP_VERSION_FOREGROUND=99
  typeset -g POWERLEVEL9K_PHP_VERSION_PROJECT_ONLY=true

  typeset -g POWERLEVEL9K_JAVA_VERSION_BACKGROUND=
  typeset -g POWERLEVEL9K_JAVA_VERSION_FOREGROUND=32
  typeset -g POWERLEVEL9K_JAVA_VERSION_PROJECT_ONLY=true
  typeset -g POWERLEVEL9K_JAVA_VERSION_FULL=false

  typeset -g POWERLEVEL9K_PACKAGE_BACKGROUND=
  typeset -g POWERLEVEL9K_PACKAGE_FOREGROUND=117

  # ------------------------ OTHER SEGMENTS ------------------------
  # the number of jobs, when more than one
  typeset -g POWERLEVEL9K_BACKGROUND_JOBS_VERBOSE=true

  # direnv: a folder with a key (nf-md-folder_key), the directory's environment loaded, in place of p10k's ▼
  typeset -g POWERLEVEL9K_DIRENV_ICON='\U000F08AC'

  typeset -g POWERLEVEL9K_NORDVPN_{DISCONNECTED,CONNECTING,DISCONNECTING}_CONTENT_EXPANSION=
  typeset -g POWERLEVEL9K_NORDVPN_{DISCONNECTED,CONNECTING,DISCONNECTING}_VISUAL_IDENTIFIER_EXPANSION=

  typeset -g POWERLEVEL9K_LOAD_WHICH=5
  typeset -g POWERLEVEL9K_LOAD_NORMAL_FOREGROUND=66
  typeset -g POWERLEVEL9K_LOAD_WARNING_FOREGROUND=178
  typeset -g POWERLEVEL9K_LOAD_CRITICAL_FOREGROUND=166
  typeset -g POWERLEVEL9K_RAM_FOREGROUND=66
  typeset -g POWERLEVEL9K_SWAP_FOREGROUND=96

  typeset -g POWERLEVEL9K_TODO_HIDE_ZERO_TOTAL=true
  typeset -g POWERLEVEL9K_TODO_HIDE_ZERO_FILTERED=false

  typeset -g POWERLEVEL9K_TIMEWARRIOR_CONTENT_EXPANSION='${P9K_CONTENT:0:24}${${P9K_CONTENT:24}:+…}'

  # ------------------------ FINAL ------------------------
  typeset -g POWERLEVEL9K_TRANSIENT_PROMPT=off
  typeset -g POWERLEVEL9K_INSTANT_PROMPT=$([[ $full_tty -eq 1 ]] && echo verbose || echo off)
  typeset -g POWERLEVEL9K_DISABLE_HOT_RELOAD=true

  (( ! $+functions[p10k] )) || p10k reload
}

typeset -g POWERLEVEL9K_CONFIG_FILE=${${(%):-%x}:a}
(( ${#p10k_config_opts} )) && setopt ${p10k_config_opts[@]}
'builtin' 'unset' 'p10k_config_opts'
