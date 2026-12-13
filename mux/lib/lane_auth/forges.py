"""gh and glab argvs: their command words, the merge endpoints of their api commands, and their alias lists."""
from __future__ import annotations

import posixpath
import re
import urllib.parse
from collections.abc import Iterator

from .base import Uncheckable
from .kubeconfig import _quoted, _scalar


# gh's own commands (gh 2.105): an alias never shadows one; any other first word may be an alias.
GH_COMMANDS = frozenset((
    "accessibility actions agent-task alias api attestation auth browse cache codespace completion config "
    "copilot discussion environment event exit-codes extension formatting gist gpg-key help issue label "
    "licenses mintty org pr preview project reference release repo ruleset run search secret skill ssh-key "
    "status telemetry variable version workflow").split())


GH_VALUED_SHORT = set("RXHfFqtp")  # gh's valued one-letter flags, before and after its command words
GH_VALUED_LONG = {"--repo", "--hostname", "--header", "--field", "--raw-field", "--jq", "--template", "--input",
                  "--cache", "--method", "--preview"}
# GraphQL mutations that merge (system review carbon-b F7): GitHub's merge, auto-merge, merge queue and branch merge,
# GitLab's merge request accept. A GraphQL name is written as is (no escape), so its word in a field is the mutation.
GRAPHQL_MERGES = re.compile(r"(?<![A-Za-z0-9_])(mergePullRequest|enablePullRequestAutoMerge|enqueuePullRequest|"
                            r"mergeBranch|mergeRequestAccept)(?![A-Za-z0-9_])")
# The field flags of `gh api` and `glab api` (-f/--raw-field, -F/--field) and the request body flag (--input).
API_FIELD_SHORT = {"-f", "-F"}
API_FIELD_LONG = {"--raw-field", "--field"}
# glab (1.131-1.132): `mr merge` (alias `accept`), and `glab api` PUT on .../merge_requests/<iid>/merge
# (glab_api_merge). Cobra finds a subcommand past flags; a flag other than these booleans takes the next word as its
# value (cobra's stripFlags).
GLAB_BOOLEAN_FLAGS = {"-h", "--help", "-v", "--version"}
# `glab api`'s own flags (pflag: anywhere in the argv, long ones never abbreviated, `--x=V`, `--x V`, short ones
# clustered as -iXPUT or -X=PUT); after `--` every word is an argument.
GLAB_API_BOOLEAN = {"-h", "--help", "-i", "--include", "--paginate", "--silent"}
GLAB_API_VALUED = {"-F", "--field", "--form", "-H", "--header", "--hostname", "--input", "-X", "--method", "--output",
                   "--placeholder", "-f", "--raw-field"}
# A path segment glab fills in: a built-in (:id, :fullpath, :branch, ...) or a --placeholder name it was not given.
GLAB_PLACEHOLDER = re.compile(r":[A-Za-z_][A-Za-z0-9_]*")
# glab's own commands: an alias never shadows one (`glab alias set` refuses them); any other first word may be one.
GLAB_COMMANDS = frozenset((
    "alias api artifact-registry attestation auth changelog check-update ci cluster completion config "
    "container-registry dependency-firewall deploy-key deploy-token duo gpg-key help incident issue iteration job "
    "label milestone minder mr opentofu orbit packages release repo runner runner-controller schedule search "
    "securefile security service-account skills snippet ssh-key stack timelog todo token user variable version "
    "whatsnew work-items").split())


def glab_words(args: list[str]) -> list[str]:
    """The command words of a glab argv as cobra finds them: flags dropped, a valued flag's separate value too
    (any flag but the boolean -h/--help/-v/--version, without `=`, as cobra assumes for one it does not know), up
    to `--`."""
    words: list[str] = []
    index = 0
    while index < len(args):
        word = args[index]
        index += 1
        if word == "--":
            break
        if word.startswith("-") and word != "-":
            if "=" not in word and word not in GLAB_BOOLEAN_FLAGS and (word.startswith("--") or len(word) == 2):
                index += 1
            continue
        words.append(word)
    return words


def glab_api_parts(args: list[str]) -> tuple[list[str], dict[str, str], list[str], bool, set[str]]:
    """A `glab api` argv read with glab api's flag table (GLAB_API_BOOLEAN, GLAB_API_VALUED): (every -X/--method
    value, the --placeholder names given, the positionals, whether a flag the table does not know may have taken a
    value, the flags named)."""
    methods: list[str] = []
    placeholders: dict[str, str] = {}
    positionals: list[str] = []
    flags: set[str] = set()
    unknown = False
    index = 0
    while index < len(args):
        word = args[index]
        index += 1
        if word == "--":
            positionals += args[index:]
            break
        if not word.startswith("-") or word == "-":
            positionals.append(word)
            continue
        pairs: list[tuple[str, str | None]] = []
        if word.startswith("--"):
            name, equals, value = word.partition("=")
            if name in GLAB_API_VALUED and not equals:
                value, index = (args[index], index + 1) if index < len(args) else ("", index)
            pairs.append((name, value if name in GLAB_API_VALUED else None))
            unknown = unknown or (name not in GLAB_API_VALUED and name not in GLAB_API_BOOLEAN)
        else:
            cluster = word[1:]
            while cluster:
                name, cluster = f"-{cluster[0]}", cluster[1:]
                if name in GLAB_API_VALUED:
                    if cluster:
                        value = cluster[1:] if cluster.startswith("=") else cluster
                    else:
                        value, index = (args[index], index + 1) if index < len(args) else ("", index)
                    pairs.append((name, value))
                    break
                pairs.append((name, None))
                unknown = unknown or name not in GLAB_API_BOOLEAN
        for name, value in pairs:
            flags.add(name)
            if name in ("-X", "--method") and value is not None:
                methods.append(value)
            elif name == "--placeholder" and value is not None and "=" in value:
                key, _, filled = value.partition("=")
                placeholders[key] = filled
    return methods, placeholders, positionals, unknown, flags


def glab_api_merge(args: list[str]) -> bool:
    """Whether a `glab api` argv may PUT on a merge request's merge endpoint, read with glab api's flag table
    (glab_api_parts): the method any -X/--method value names (pflag keeps the last; any PUT counts), the endpoint
    the first argument after `api` (each argument, when a flag the table does not know may have taken a value), its
    --placeholder names filled in and any other placeholder segment matching every name (glab_merge_endpoint)."""
    methods, placeholders, positionals, unknown, _ = glab_api_parts(args)
    if "PUT" not in (method.strip().upper() for method in methods):
        return False
    if positionals[:1] != ["api"]:
        return False
    endpoints = positionals[1:] if unknown else positionals[1:2]
    return any(glab_merge_endpoint(endpoint, placeholders) for endpoint in endpoints)


def merge_segments(path: str, collection: str, wild: re.Pattern[str] | None = None) -> bool:
    """Whether a percent-decoded API path names <collection>/<id>/merge, read both as written (empty segments
    dropped: `//`) and normalised (`.` and `..` resolved), case-insensitively; a segment matching `wild` (a
    placeholder) matches any name."""
    for segments in ([part for part in path.split("/") if part],
                     [part for part in posixpath.normpath("/" + path).split("/") if part]):
        wilds = [bool(wild and wild.search(part)) for part in segments]
        for at in range(len(segments) - 2):
            if ((wilds[at] or segments[at].lower() == collection)
                    and (wilds[at + 2] or segments[at + 2].lower() == "merge")):
                return True
    return False


def gh_merge_endpoint(endpoint: str) -> bool:
    """Whether a gh api endpoint (a URL or a path) may name a pull request's merge endpoint, .../pulls/<n>/merge:
    its path (no query or fragment), percent-decoded, as written and normalised (merge_segments), as the server
    reads it (system review carbon-b F7: `pulls/12//merge`, `pulls/12/./merge`, `pulls/12/%6derge`)."""
    path = re.split(r"[?#]", endpoint, maxsplit=1)[0]
    return merge_segments(urllib.parse.unquote(path), "pulls")


def api_fields(args: list[str], short_valued: set[str], long_valued: set[str]) -> tuple[list[str], bool]:
    """The field values of a `gh api` or `glab api` argv (-f/-F/--raw-field/--field, `-fK=V`, `-f K=V`,
    `--field=K=V`, `--field K=V`, a short field flag last in a cluster such as `-iF`) and whether it sends a request
    body from a file or stdin (--input). short_valued and long_valued: the tool's valued flags (their values are
    skipped, never read as flags). Up to `--`."""
    fields: list[str] = []
    has_input = False
    index = 0
    while index < len(args):
        word = args[index]
        index += 1
        if word == "--":
            break
        if word.startswith("--"):
            name, equals, value = word.partition("=")
            if name in long_valued and not equals:
                value, index = (args[index], index + 1) if index < len(args) else ("", index)
            if name in API_FIELD_LONG:
                fields.append(value)
            has_input = has_input or name == "--input"
        elif word.startswith("-") and len(word) > 1:
            for offset, letter in enumerate(word[1:], start=1):
                if f"-{letter}" not in short_valued:
                    continue
                value = word[offset + 1:]
                if not value:
                    value, index = (args[index], index + 1) if index < len(args) else ("", index)
                elif value.startswith("="):
                    value = value[1:]
                if f"-{letter}" in API_FIELD_SHORT:
                    fields.append(value)
                break
    return fields, has_input


def graphql_merge(endpoints: list[str], fields: list[str], has_input: bool) -> bool:
    """Whether a `gh api` or `glab api` call may run a GraphQL merge mutation (GRAPHQL_MERGES): a field naming one,
    whatever the endpoint; or, on a graphql endpoint, a query the guard cannot read (a field from a file or stdin,
    `query=@FILE`, or a body from --input): fail closed (system review carbon-b F7)."""
    if any(GRAPHQL_MERGES.search(field) for field in fields):
        return True
    graphql = any(posixpath.basename(re.split(r"[?#]", endpoint, maxsplit=1)[0].rstrip("/")).lower() == "graphql"
                  for endpoint in endpoints)
    return graphql and (has_input or any(field.partition("=")[2].startswith("@") for field in fields))


def gh_api_merge(args: list[str], positionals: list[str]) -> bool:
    """Whether a `gh api` argv (positionals: its words as gh_words reads them) may merge a pull request: a PUT on a
    merge endpoint (gh_merge_endpoint, any word: a flag the guard misreads cannot hide one) or a GraphQL merge
    (graphql_merge)."""
    if (gh_method(args) or "").upper() == "PUT" and any(gh_merge_endpoint(word) for word in args[1:]):
        return True
    fields, has_input = api_fields(args, {f"-{letter}" for letter in GH_VALUED_SHORT}, GH_VALUED_LONG)
    return graphql_merge(positionals[1:2], fields, has_input)


def glab_api_graphql_merge(args: list[str]) -> bool:
    """Whether a `glab api` argv may run a GraphQL merge (graphql_merge), its fields read with glab api's flag
    table (GLAB_API_VALUED)."""
    fields, has_input = api_fields(args, {flag for flag in GLAB_API_VALUED if not flag.startswith("--")},
                                   {flag for flag in GLAB_API_VALUED if flag.startswith("--")})
    return graphql_merge(glab_words(args)[1:2], fields, has_input)


def glab_merge_endpoint(endpoint: str, placeholders: dict[str, str]) -> bool:
    """Whether a glab api endpoint may name .../merge_requests/<iid>/merge: its path (no query or fragment), the
    given placeholders filled in (:name, the longest name first), percent-decoded, read both as written (empty
    segments dropped: `//`) and normalised (`.` and `..` resolved), a segment holding any other placeholder matching
    any name."""
    path = re.split(r"[?#]", endpoint, maxsplit=1)[0]
    for name in sorted(placeholders, key=len, reverse=True):
        path = re.sub(rf":{re.escape(name)}(?![A-Za-z0-9_])", lambda _: placeholders[name], path)
    return merge_segments(urllib.parse.unquote(path), "merge_requests", GLAB_PLACEHOLDER)


def parse_glab_aliases(text: str) -> dict[str, str]:
    """`glab alias list`: a header line `Alias<TAB>Command`, then one `NAME<TAB>EXPANSION` per alias. A line it
    cannot read raises Uncheckable."""
    aliases: dict[str, str] = {}
    for number, line in enumerate(text.splitlines()):
        if not line.strip() or (number == 0 and line.split("\t") == ["Alias", "Command"]):
            continue
        name, tab, expansion = line.partition("\t")
        if not tab or not name or name != name.strip():
            raise Uncheckable("glab's aliases (a line of glab alias list it cannot read)")
        aliases[name] = expansion
    return aliases


def gh_words(args: list[str]) -> Iterator[tuple[int, str | None]]:
    """gh's argv read as pflag reads it: (index, the word) for a positional, (index, None) for a flag or a
    flag's value; `-X=PUT`, `-iXPUT` and `-iX PUT` set -X. Everything after `--` is positional."""
    index = 0
    while index < len(args):
        word = args[index]
        if word == "--":
            for rest in range(index + 1, len(args)):
                yield rest, args[rest]
            return
        if word.startswith("--"):
            yield index, None
            if "=" not in word and word in GH_VALUED_LONG and index + 1 < len(args):
                index += 1
                yield index, None
        elif word.startswith("-") and len(word) > 1:
            yield index, None
            for offset, letter in enumerate(word[1:], start=1):
                if letter in GH_VALUED_SHORT:
                    if offset == len(word) - 1 and index + 1 < len(args):  # its value is the next word
                        index += 1
                        yield index, None
                    break
        else:
            yield index, word
        index += 1


def gh_method(args: list[str]) -> str | None:
    """The last -X/--method value of a gh command line, read as pflag reads it (gh_words): `-X=PUT`, `-iXPUT`,
    `-iX PUT`, `--method PUT`; the value of another valued flag (`-t --method=GET`, `-H "-XGET: 1"`) is a value,
    never a flag."""
    method = None
    index = 0
    while index < len(args):
        word = args[index]
        if word == "--":
            break
        if word.startswith("--"):
            name, has_value, value = word.partition("=")
            if name == "--method":
                if has_value:
                    method = value
                elif index + 1 < len(args):
                    method, index = args[index + 1], index + 1
            elif name in GH_VALUED_LONG and not has_value:
                index += 1  # its value is the next word
        elif word.startswith("-") and len(word) > 1:
            for offset, letter in enumerate(word[1:], start=1):
                if letter not in GH_VALUED_SHORT:
                    continue
                value = word[offset + 1:]
                if not value and index + 1 < len(args):
                    value, index = args[index + 1], index + 1  # its value is the next word
                if letter == "X":
                    method = value[1:] if value.startswith("=") else value
                break
        index += 1
    return method


def parse_gh_aliases(text: str) -> dict[str, str]:
    """`gh alias list`: a YAML map of alias -> expansion (one-word or multi-word keys, plain, quoted or block
    scalar values). A line it cannot read raises Uncheckable."""
    aliases: dict[str, str] = {}
    lines = text.splitlines()
    index = 0
    while index < len(lines):
        line = lines[index]
        index += 1
        if not line.strip() or line.lstrip().startswith("#"):
            continue
        if line[0].isspace():
            raise Uncheckable("gh's aliases (an indented line of gh alias list)")
        if line[0] in "\"'":
            key, rest = _quoted(line)
            separator, value = (":", rest[1:]) if rest.startswith(":") else ("", rest)
        else:
            key, separator, value = line.partition(": ")
            if not separator and line.rstrip().endswith(":"):
                key, separator, value = line.rstrip()[:-1], ":", ""
        if not separator:
            raise Uncheckable("gh's aliases (a line of gh alias list without a value)")
        value = value.strip()
        if value[:1] in ("|", ">"):
            block = []
            while index < len(lines) and (not lines[index].strip() or lines[index][0].isspace()):
                block.append(lines[index].strip())
                index += 1
            aliases[key.strip()] = ("\n" if value[0] == "|" else " ").join(block).strip()
        elif value[:1] in ("[", "{", "&", "*"):
            raise Uncheckable("gh's aliases (a YAML value the guard does not read)")
        else:
            aliases[key.strip()] = _scalar(value)
    return aliases


# Ref deletion or update through a forge's API (#116, PR #135 review): never judged merged. A `git push --delete` is
# judged by the lane's pre-push hook on git's own remote tip, compared and swapped by the server; an API call has
# neither (a host, a repository or a placeholder the guard does not resolve, no compare-and-swap), so any of these needs
# push-force under every capability set: a gh api DELETE, PATCH or PUT whose path, percent-decoded, read as written or
# normalised, case-insensitively, names git/refs; a glab api DELETE naming repository/branches, merged_branches or
# tags (its --placeholder values filled in, any other placeholder segment matching any name); and a GraphQL ref
# mutation (GRAPHQL_REF_WRITES) in a field, or a graphql request body the guard cannot read (--input, a field from a
# file).
GRAPHQL_REF_WRITES = re.compile(r"(?<![A-Za-z0-9_])(deleteRef|updateRef|updateRefs)(?![A-Za-z0-9_])")
GH_REF_WRITE_METHODS = frozenset(("DELETE", "PATCH", "PUT"))
GLAB_REF_COLLECTIONS = ("branches", "merged_branches", "tags")


def path_readings(endpoint: str) -> list[list[str]]:
    """The lowercased segments of an API endpoint's path (a URL's path, no query or fragment), percent-decoded, as
    written (empty segments dropped) and normalised (`.` and `..` resolved)."""
    path = re.split(r"[?#]", endpoint, maxsplit=1)[0]
    if "://" in path:
        path = urllib.parse.urlsplit(path).path
    decoded = urllib.parse.unquote(path).lower()
    return [[part for part in decoded.split("/") if part],
            [part for part in posixpath.normpath("/" + decoded).split("/") if part]]


def names_pair(segments: list[str], first: str, seconds: tuple[str, ...], wild: re.Pattern[str] | None = None) -> bool:
    """Whether `first` is followed by one of `seconds` among the segments; a segment matching `wild` (a glab
    placeholder) matches any name."""
    def matches(segment: str, names: tuple[str, ...]) -> bool:
        return segment in names or bool(wild and wild.fullmatch(segment))
    return any(matches(segments[at], (first,)) and matches(segments[at + 1], seconds)
               for at in range(len(segments) - 1))


def graphql_ref_write(endpoints: list[str], fields: list[str], has_input: bool) -> bool:
    """Whether a `gh api` or `glab api` call may run a GraphQL ref mutation (GRAPHQL_REF_WRITES): a field naming
    one, whatever the endpoint; or, on a graphql endpoint, a query the guard cannot read (a field from a file or
    stdin, `query=@FILE`, or a body from --input): fail closed, as graphql_merge."""
    if any(GRAPHQL_REF_WRITES.search(field) for field in fields):
        return True
    graphql = any(posixpath.basename(re.split(r"[?#]", endpoint, maxsplit=1)[0].rstrip("/")).lower() == "graphql"
                  for endpoint in endpoints)
    return graphql and (has_input or any(field.partition("=")[2].startswith("@") for field in fields))


def gh_api_ref_write(args: list[str], positionals: list[str]) -> bool:
    """Whether a `gh api` argv (positionals: its words as gh_words reads them) may delete or rewrite a git ref: a
    DELETE, PATCH or PUT (any -X/--method value) with any word naming git/refs, or a GraphQL ref mutation
    (graphql_ref_write)."""
    methods = [gh_method(args) or ""]
    methods += [word.partition("=")[2] for word in args if word.startswith("--method=")]
    if GH_REF_WRITE_METHODS & {method.strip().upper() for method in methods} and any(
            names_pair(segments, "git", ("refs",)) for word in args[1:] for segments in path_readings(word)):
        return True
    fields, has_input = api_fields(args, {f"-{letter}" for letter in GH_VALUED_SHORT}, GH_VALUED_LONG)
    return graphql_ref_write(positionals[1:2], fields, has_input)


def glab_api_ref_write(args: list[str]) -> bool:
    """Whether a `glab api` argv may delete a branch or tag: a DELETE (any -X/--method value) with any word naming
    repository/branches, merged_branches or tags once its --placeholder values are filled in (any other placeholder
    segment matching any name: `projects/:id/repository/:x/main`), or a GraphQL ref mutation
    (graphql_ref_write)."""
    methods, placeholders, _, _, _ = glab_api_parts(args)
    if "DELETE" in (method.strip().upper() for method in methods):
        for word in args[1:]:
            for name in sorted(placeholders, key=len, reverse=True):
                word = re.sub(rf":{re.escape(name)}(?![A-Za-z0-9_])", lambda _: placeholders[name], word)
            if any(names_pair(segments, "repository", GLAB_REF_COLLECTIONS, GLAB_PLACEHOLDER)
                   for segments in path_readings(word)):
                return True
    fields, has_input = api_fields(args, {flag for flag in GLAB_API_VALUED if not flag.startswith("--")},
                                   {flag for flag in GLAB_API_VALUED if flag.startswith("--")})
    return graphql_ref_write(glab_words(args)[1:2], fields, has_input)


def flag_values(args: list[str], short: str, long: str) -> list[str]:
    """Every value of a valued flag (`-R V`, `-RV`, `--repo V`, `--repo=V`) up to `--`: the repository a gh, glab
    or forge-task command names (lane_auth/scope.py). A short-flag cluster holding the letter after its first one
    (`-dR V`, which the guard does not read with each tool's flag table) counts as "": a repository it cannot
    read (fail closed)."""
    values: list[str] = []
    index = 0
    while index < len(args):
        word = args[index]
        if word == "--":
            break
        if word in (short, long):
            if index + 1 < len(args):
                values.append(args[index + 1])
            index += 2
            continue
        if word.startswith(long + "="):
            values.append(word[len(long) + 1:])
        elif word.startswith(short) and len(word) > len(short) and not word.startswith("--"):
            values.append(word[len(short):].removeprefix("="))
        elif word.startswith("-") and not word.startswith("--") and short[1:] in word[2:]:
            values.append("")
        index += 1
    return values


def api_repository(args: list[str], positionals: list[str], gitlab: bool) -> str | None:
    """The repository a `gh api` or `glab api` endpoint names (repos/<owner>/<repo>/..., projects/<project>/...),
    "" when it names one the guard cannot read (a URL, an encoded or doubled path, an unknown placeholder, a GraphQL
    call: it may name any), None when it names the current one ({owner}/{repo}, :id, :fullpath) or none."""
    endpoint = positionals[1] if len(positionals) > 1 else ""
    if endpoint.rstrip("/").lower().endswith("graphql"):
        return ""
    path = re.split(r"[?#]", endpoint, maxsplit=1)[0]
    if "://" in path or "//" in path.lstrip("/"):
        return ""
    if gitlab:
        found = re.fullmatch(r"/?projects/([^/]+)(?:/.*)?", path)
        if not found:
            return None if not path.lstrip("/").startswith("projects") else ""
        project = found.group(1)
        if project in (":id", ":fullpath"):
            return None
        return "" if GLAB_PLACEHOLDER.search(project) else urllib.parse.unquote(project)
    found = re.fullmatch(r"/?repos/([^/]+)/([^/]+)(?:/.*)?", path)
    if not found:
        return None if not path.lstrip("/").startswith("repos") else ""
    owner, repo = found.groups()
    if (owner, repo) == ("{owner}", "{repo}") or (owner, repo) == (":owner", ":repo"):
        return None
    return "" if "%" in owner + repo or "{" in owner + repo else f"{owner}/{repo}"
