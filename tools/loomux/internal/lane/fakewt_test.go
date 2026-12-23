package lane

// FAKE_WT of tools/mux/tests/lane/test_lane_coordination.py: Worktrunk's `wt switch` answering with its JSON.
const fakeWT = `#!/bin/sh
echo "wt $*" >> "$FAKE_LOG"
if [ -n "$FAKE_WT_GATE" ]; then
  : > "$FAKE_WT_GATE.reached"; i=0
  while [ ! -e "$FAKE_WT_GATE" ] && [ $i -lt 400 ]; do sleep 0.05; i=$((i+1)); done
fi
if [ "$3" = remove ]; then # wt -C <primary> remove ... <path>: git's own removal, which refuses a dirty worktree
  for last; do :; done
  if [ -n "$FAKE_WT_REMOVE_FAIL" ]; then echo "wt: cannot remove $last" >&2; exit 1; fi
  exec git -C "$2" worktree remove "$last"
fi
branch=""; prev=""
for a; do
  case "$a" in -*) ;; *) case "$prev" in -C|--base|--format) ;; *) [ "$a" = switch ] || branch="$a" ;; esac ;; esac
  prev="$a"
done
path="$FAKE_WT_DIR/wt-$(echo "$branch" | tr / -)"
mkdir -p "$path"
case " $* " in
  *" --create "*) ;;
  *) if git -C "$2" show-ref --verify --quiet "refs/remotes/origin/$branch"; then
       git -C "$2" branch -q --track "$branch" "origin/$branch"
       printf '{"action":"created","branch":"%s","path":"%s","created_branch":false,"from_remote":"origin/%s"}\n' \
         "$branch" "$path" "$branch"
       exit 0
     fi ;;
esac
printf '{"action":"created","branch":"%s","path":"%s","created_branch":true,"base_branch":"main"}\n' "$branch" "$path"
`
