package shared

// GitGrantKey is the lane record's key for the destructive git forms its brief grants (#478): a list of GitForms
// names, written by `lane brief` (`--git-grant`, repeatable; an empty list when none) and read by the lane guard
// (bgguard's lane check). A record without it, or one the guard cannot read, grants nothing.
const GitGrantKey = "git_grant"

// The destructive git forms the lane guard refuses in a lane unless its record grants them.
const (
	GitResetHard    = "reset-hard"    // git reset --hard
	GitDiscard      = "discard"       // git checkout -- / -f / ., git restore of the worktree, git switch -f
	GitClean        = "clean"         // git clean -f
	GitStashDrop    = "stash-drop"    // git stash drop / clear
	GitBranchDelete = "branch-delete" // git branch -D (--delete --force)
	GitForcePush    = "force-push"    // git push --force / --force-with-lease / -f / +refspec / --mirror
)

// GitForms are the grantable forms, in the order a refusal names them.
var GitForms = []string{GitResetHard, GitDiscard, GitClean, GitStashDrop, GitBranchDelete, GitForcePush}
