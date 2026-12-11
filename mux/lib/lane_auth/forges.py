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
GH_MERGE_ENDPOINT = re.compile(r"(^|/)pulls/\d+/merge(/|\?|#|$)", re.IGNORECASE)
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


def glab_api_merge(args: list[str]) -> bool:
    """Whether a `glab api` argv may PUT on a merge request's merge endpoint, read with glab api's flag table
    (GLAB_API_BOOLEAN, GLAB_API_VALUED): the method any -X/--method value names (pflag keeps the last; any PUT
    counts), the endpoint the first argument after `api` (each argument, when a flag the table does not know may
    have taken a value), its --placeholder names filled in and any other placeholder segment matching every name
    (glab_merge_endpoint)."""
    methods: list[str] = []
    placeholders: dict[str, str] = {}
    positionals: list[str] = []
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
                unknown = unknown or name not in GLAB_API_BOOLEAN
        for name, value in pairs:
            if name in ("-X", "--method") and value is not None:
                methods.append(value)
            elif name == "--placeholder" and value is not None and "=" in value:
                key, _, filled = value.partition("=")
                placeholders[key] = filled
    if "PUT" not in (method.strip().upper() for method in methods):
        return False
    if positionals[:1] != ["api"]:
        return False
    endpoints = positionals[1:] if unknown else positionals[1:2]
    return any(glab_merge_endpoint(endpoint, placeholders) for endpoint in endpoints)


def glab_merge_endpoint(endpoint: str, placeholders: dict[str, str]) -> bool:
    """Whether a glab api endpoint may name .../merge_requests/<iid>/merge: its path (no query or fragment), the
    given placeholders filled in (:name, the longest name first), percent-decoded, read both as written (empty
    segments dropped: `//`) and normalised (`.` and `..` resolved), a segment holding any other placeholder matching
    any name."""
    path = re.split(r"[?#]", endpoint, maxsplit=1)[0]
    for name in sorted(placeholders, key=len, reverse=True):
        path = re.sub(rf":{re.escape(name)}(?![A-Za-z0-9_])", lambda _: placeholders[name], path)
    path = urllib.parse.unquote(path)
    for segments in ([part for part in path.split("/") if part],
                     [part for part in posixpath.normpath("/" + path).split("/") if part]):
        wild = [bool(GLAB_PLACEHOLDER.search(part)) for part in segments]
        for at in range(len(segments) - 2):
            if ((wild[at] or segments[at].lower() == "merge_requests")
                    and (wild[at + 2] or segments[at + 2].lower() == "merge")):
                return True
    return False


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
