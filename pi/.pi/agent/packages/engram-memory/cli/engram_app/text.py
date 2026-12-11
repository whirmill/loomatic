"""Note text: secrets, limits and input."""
from __future__ import annotations

import argparse
import os
import re
import sys

from .config import CHECKPOINT_LIMIT, CHECKPOINT_PREFIX

# A pattern whose first part scans a run of characters (a JWT segment, a URL scheme) and fails
# only after it must not start at every position of that run: on a long run without a secret that
# is quadratic (20+ s for a 50 KB checkpoint). Such a pattern starts only where its run
# starts (the lookbehind) and puts the characters before the secret in group `keep`, which
# redact() leaves in place: it matches exactly where the unanchored pattern did, in linear time.
SECRET_PATTERNS = (
    r"-----BEGIN [A-Z ]*PRIVATE KEY-----",
    r"\b(?:gh[pousr]_[A-Za-z0-9_]{20,}|github_pat_[A-Za-z0-9_]{20,}|glpat-[\w-]{20,})",
    r"\b(?:sk-[A-Za-z0-9_-]{20,}|(?:AKIA|ASIA)[A-Z0-9]{16}|npm_[A-Za-z0-9]{30,})",
    r"\bxox[baprs]-[A-Za-z0-9-]{10,}",
    # Every start inside one [\w-] run ends its first segment where the run ends, so the lookahead
    # checks the rest once per run and the lazy prefix then stops at the first `eyJ` that fits.
    r"(?<![\w-])(?=[\w-]*\.eyJ[\w-]+\.[\w-])(?P<keep>[\w-]*?)\beyJ[\w-]+\.eyJ[\w-]+\.[\w-]+",
    r"\b(?:authorization\s*[:=]\s*|bearer\s+|(?:api[_-]?key|token|secret|password)\s*[:=]\s*)\S+",
    # The scheme starts at the first letter of its [a-z0-9+.-] run; the digits and signs before it stay.
    r"(?<![a-z0-9+.-])(?P<keep>[0-9+.-]*)[a-z][a-z0-9+.-]*://[^\s/@:]+:[^\s/@]+@", r"</?private\b",
)
SECRETS = tuple(re.compile(pattern, re.I) for pattern in SECRET_PATTERNS)


def masked(match: re.Match[str]) -> str:
    return (match.groupdict().get("keep") or "") + "[redacted]"


def reject_secrets(text: str) -> None:
    if any(pattern.search(text) for pattern in SECRETS):
        raise ValueError("Possible secret/private material rejected; use its variable name, not the value")
    for name, value in os.environ.items():
        if re.search(r"KEY|TOKEN|SECRET|PASSWORD|PASSWD|CREDENTIAL", name, re.I) and len(value) >= 8 and value in text:
            raise ValueError("Known environment credential rejected")


def redact(text: str) -> str:
    """Mask likely secrets in mechanical checkpoints instead of rejecting them."""
    for pattern in SECRETS:
        text = pattern.sub(masked, text)
    for name, value in os.environ.items():
        if re.search(r"KEY|TOKEN|SECRET|PASSWORD|PASSWD|CREDENTIAL", name, re.I) and len(value) >= 8:
            text = text.replace(value, "[redacted]")
    return text


def clip(text: str, limit: int, marker: str = "\n[...]") -> str:
    data = text.encode()
    if len(data) <= limit:
        return text
    return data[:limit].decode(errors="ignore").rstrip() + marker


def condense(summary: str, limit: int = CHECKPOINT_LIMIT) -> str:
    """Keep the sections of a Pi compaction summary that matter for a later session."""
    sections: dict[str, str] = {}
    for block in re.split(r"(?m)^(?=## )", summary.strip()):
        heading = block.splitlines()[0][3:].strip().lower() if block.startswith("## ") else ""
        sections.setdefault(heading, block.strip())
    # Pi summary headings plus the short forms the shared skill asks models to write.
    wanted = ("goal", "original request", "key decisions", "decisions", "constraints & preferences",
              "constraints", "next steps", "progress", "progress so far", "critical context")
    chosen = [sections[name] for name in wanted if name in sections]
    if not chosen:
        return clip(summary.strip(), limit)
    share = max(400, limit // len(chosen))
    return clip("\n\n".join(clip(block, share) for block in chosen), limit)


def branch_topic(branch: str | None) -> str:
    slug = re.sub(r"[^a-z0-9/_-]+", "-", (branch or "detached").lower()).strip("-/") or "detached"
    return CHECKPOINT_PREFIX + slug[:100]


def first_line(text: str, limit: int = 160) -> str:
    for line in text.splitlines():
        line = line.strip(" -*#")
        if line:
            return clip(line, limit, " …")
    return ""


def bounded(value: str, label: str, limit: int) -> None:
    if not value.strip() or len(value.encode()) > limit or "\0" in value:
        raise ValueError(f"Invalid {label}: nonblank text of at most {limit} UTF-8 bytes, no NUL "
                         f"(got {len(value.encode())} bytes)")


MISSING_TEXT = ("Missing note text: pipe the curated note on stdin or pass --text-file PATH; "
                "--evidence is only its source (max 1000 bytes)")


def save_text(args: argparse.Namespace) -> str:
    """Read the note body from --text-file or stdin; 4001 bytes are enough to detect overflow."""
    if args.text_file and args.text_file != "-":
        try:
            with open(args.text_file, "rb") as handle:
                data = handle.read(4001)
        except OSError as error:
            raise ValueError(f"Cannot read --text-file: {error.strerror}") from None
    else:
        if sys.stdin.isatty():
            raise ValueError("Supply the curated note on stdin or with --text-file PATH, "
                             "not an interactive transcript")
        data = sys.stdin.buffer.read(4001)
    try:
        text = data.decode()
    except UnicodeDecodeError:
        raise ValueError("Invalid text: note body must be UTF-8") from None
    if not text.strip():
        raise ValueError(MISSING_TEXT)
    return text
