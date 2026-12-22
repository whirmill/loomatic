// Package clonestest is the one table of remote URLs and their normalized origins (#428): lane (shared.NormalizeRemote),
// forge-task and Engram run it through their own entry point, each of which is clones.Normalize, so the three match an
// origin alike. tests/repo/origin_normalization_test.go checks each unit's table test ranges over it.
package clonestest

// Origins maps each URL to its normalized origin, in order ("": no network remote to match). It holds every row the
// units' former mirror tables pinned (recorded from the former Python normalize_remote) and the forms where those
// mirrors differed from clones.Normalize.
var Origins = [][2]string{
	// The former mirrors' rows (lane, forge-task and Engram pinned these alike).
	{"git@github.com:Owner/Repo.git", "github.com/owner/repo"},
	{"ssh://git@github.com:22/owner/repo", "github.com/owner/repo"},
	{"https://github.com/owner/repo/", "github.com/owner/repo"},
	{"https://user@gitlab.example.com/group/sub/repo.git", "gitlab.example.com/group/sub/repo"},
	{"/local/path", ""}, {"file:///x", ""}, {"", ""}, {"git@github.com:a/../b.git", ""},
	{" git@github.com:o/r.git ", "github.com/o/r"}, {"HTTPS://GitHub.com/O/R.git//", "github.com/o/r"},
	{"github.com/o", "github.com/o"}, {"git@host:o/r/", "host/o/r"},
	// One repository in each form: ssh, https, scp-like, git, a port, a user, .git, host case.
	{"git@github.com:example-user/example-repo.git", "github.com/example-user/example-repo"},
	{"https://github.com/example-user/example-repo", "github.com/example-user/example-repo"},
	{"https://GitHub.com/Example-User/Example-Repo.git/", "github.com/example-user/example-repo"},
	{"ssh://git@github.com/example-user/example-repo.git", "github.com/example-user/example-repo"},
	{"ssh://git@GITHUB.COM:2222/example-user/example-repo.git", "github.com/example-user/example-repo"},
	{"git://github.com/example-user/example-repo.git", "github.com/example-user/example-repo"},
	{"github.com:example-user/example-repo.git", "github.com/example-user/example-repo"},
	{"https://user@github.com/example-user/example-repo.git/", "github.com/example-user/example-repo"},
	// GitLab subgroups, in every form.
	{"git@gitlab.com:group/sub/project.git", "gitlab.com/group/sub/project"},
	{"https://gitlab.com/group/sub/deeper/project.git", "gitlab.com/group/sub/deeper/project"},
	{"ssh://git@gitlab.com:2222/group/sub/project", "gitlab.com/group/sub/project"},
	// The scp-like form has no port: a numeric first segment is the owner or group (the mirrors read it as a port).
	{"git@github.com:42/repo.git", "github.com/42/repo"},
	{"git@gitlab.com:2024/group/repo.git", "gitlab.com/2024/group/repo"},
	{"github.com:42/repo", "github.com/42/repo"},
	// The scheme form's port is dropped.
	{"https://gitlab.com:8443/2024/repo.git", "gitlab.com/2024/repo"},
	// No network remote: a remote helper's or another scheme, a leading "-" (an SSH option), a "." segment.
	{"ftp://github.com/a/b", ""}, {"keybase://private/user/repo", ""}, {"ext://github.com/a/b", ""},
	{"ssh://-oProxyCommand=id@github.com/owner/repo", ""}, {"-oProxyCommand=id@github.com:owner/repo.git", ""},
	{"git@-host:owner/repo", ""},
	{"git@host:a/./b", ""}, {"host/./b", ""}, {"https://github.com/./b", ""},
	{"../repo", ""}, {"~/repo", ""}, {"FILE://host/a/b", ""},
}
