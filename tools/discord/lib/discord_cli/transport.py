"""HTTP, the CDN allowlist and the token file."""
from __future__ import annotations

import json
import mimetypes
import re
import secrets
import urllib.request
from collections.abc import Callable, Iterable, Iterator
from dataclasses import dataclass
from pathlib import Path
from typing import Any

from .config import CDN_HOSTS, DOWNLOAD_CHUNK, DOWNLOAD_TIMEOUT_S, SECRETS_FILE, TOKEN_LINE
from .errors import DiscordError

Transport = Callable[[str, str, dict[str, str], "bytes | None"], tuple[int, dict[str, str], bytes]]
# A CDN GET: status, lower-case headers, body chunks (an iterable; closed by the caller when it has close()).
Fetch = Callable[[str, dict[str, str]], tuple[int, dict[str, str], Iterable[bytes]]]


# Only Python's built-in table: the system's mime.types files would make a type differ between machines.
_MIME_TYPES = mimetypes.MimeTypes()


@dataclass(frozen=True)
class Upload:
    """A file to attach to a message: its basename, content type and bytes (read once, before any request)."""
    filename: str
    content_type: str
    data: bytes

    @classmethod
    def of(cls, filename: str, data: bytes) -> "Upload":
        return cls(filename, _MIME_TYPES.guess_type(filename)[0] or "application/octet-stream", data)

    def describe(self) -> dict[str, object]:
        return {"filename": self.filename, "size": len(self.data), "content_type": self.content_type}


def _quoted(value: str) -> str:
    """A Content-Disposition parameter value: quotes and line breaks percent-encoded, as browsers do."""
    return value.replace("\r", "%0D").replace("\n", "%0A").replace('"', "%22")


def multipart_body(payload: dict[str, object], uploads: list[Upload]) -> tuple[str, bytes]:
    """A message with attachments (multipart/form-data): payload_json, then files[0..n].

    payload_json gets an `attachments` list naming each file by its index; returns (content type, body).
    """
    payload = {**payload, "attachments": [{"id": i, "filename": u.filename} for i, u in enumerate(uploads)]}
    boundary = "discord-cli-" + secrets.token_hex(16)
    while any(boundary.encode() in u.data for u in uploads):  # 128 random bits: practically never repeats
        boundary = "discord-cli-" + secrets.token_hex(16)
    parts = [b'Content-Disposition: form-data; name="payload_json"\r\nContent-Type: application/json\r\n\r\n'
             + json.dumps(payload, ensure_ascii=False).encode()]
    parts += [(f'Content-Disposition: form-data; name="files[{i}]"; filename="{_quoted(u.filename)}"\r\n'
               f"Content-Type: {u.content_type}\r\n\r\n").encode() + u.data for i, u in enumerate(uploads)]
    dash = b"--" + boundary.encode()
    body = b"".join(dash + b"\r\n" + part + b"\r\n" for part in parts) + dash + b"--\r\n"
    return f"multipart/form-data; boundary={boundary}", body


class _NoRedirects(urllib.request.HTTPRedirectHandler):
    """Never follow an API redirect: urllib would copy the Authorization header to the new URL."""

    def redirect_request(self, req: Any, fp: Any, code: int, msg: str, headers: Any, newurl: str) -> Any:
        fp.close()
        raise DiscordError(f"Discord API redirected to {urllib.parse.urlsplit(newurl).hostname}; not followed")


def urllib_transport(method: str, url: str, headers: dict[str, str], data: bytes | None) -> tuple[int, dict[str, str], bytes]:
    """One HTTPS request, redirects refused; HTTP errors are responses too. Header names come back lower-case."""
    request = urllib.request.Request(url, data=data, headers=headers, method=method)
    opener = urllib.request.build_opener(_NoRedirects())
    try:
        with opener.open(request, timeout=30) as response:
            return response.status, {k.lower(): v for k, v in response.headers.items()}, response.read()
    except urllib.error.HTTPError as error:
        return error.code, {k.lower(): v for k, v in (error.headers or {}).items()}, error.read()
    except (urllib.error.URLError, TimeoutError, OSError) as error:
        reason = getattr(error, "reason", error)
        raise DiscordError(f"network error: {reason}") from None


def cdn_url_allowed(url: str | None) -> bool:
    """https on cdn.discordapp.com or media.discordapp.net, default port, no credentials."""
    if not url:
        return False
    try:
        parts = urllib.parse.urlsplit(url)
        port = parts.port
    except ValueError:
        return False
    return (parts.scheme == "https" and (parts.hostname or "") in CDN_HOSTS and port in (None, 443)
            and not parts.username and not parts.password)


class _CdnRedirects(urllib.request.HTTPRedirectHandler):
    """Follow a redirect only to another allowed CDN URL."""

    def redirect_request(self, req: Any, fp: Any, code: int, msg: str, headers: Any, newurl: str) -> Any:
        if not cdn_url_allowed(newurl):
            raise DiscordError(f"the CDN redirected to a host that is not allowed ({urllib.parse.urlsplit(newurl).hostname})")
        return super().redirect_request(req, fp, code, msg, headers, newurl)


def urllib_fetch(url: str, headers: dict[str, str]) -> tuple[int, dict[str, str], Iterable[bytes]]:
    """One streamed CDN GET with a bounded socket timeout; HTTP errors are responses too."""
    opener = urllib.request.build_opener(_CdnRedirects())
    try:
        response = opener.open(urllib.request.Request(url, headers=headers, method="GET"), timeout=DOWNLOAD_TIMEOUT_S)
    except urllib.error.HTTPError as error:
        status, error_headers = error.code, {k.lower(): v for k, v in (error.headers or {}).items()}
        error.close()
        return status, error_headers, []
    except (urllib.error.URLError, TimeoutError, OSError) as error:
        raise DiscordError(f"network error: {getattr(error, 'reason', error)}") from None

    def chunks() -> Iterator[bytes]:
        with response:
            while chunk := response.read(DOWNLOAD_CHUNK):
                yield chunk
    return response.status, {k.lower(): v for k, v in response.headers.items()}, chunks()


def token_from_secrets(home: str | None) -> str:
    """DISCORD_BOT_TOKEN from a literal export line of ~/.config/zsh/secrets.zsh; the file is never run.

    The last export line wins, as in the shell; a non-literal last value gives no token.
    """
    path = (Path(home) if home else Path.home()) / SECRETS_FILE
    try:
        with path.open(encoding="utf-8", errors="replace") as handle:
            text = handle.read(1024 * 1024)
    except OSError:
        return ""
    token = ""
    for line in text.splitlines():
        if re.match(r"\s*export\s+DISCORD_BOT_TOKEN=", line):
            match = TOKEN_LINE.fullmatch(line)
            token = (match.group(1) if match.group(1) is not None else match.group(2)) if match else ""
    return token.strip()
