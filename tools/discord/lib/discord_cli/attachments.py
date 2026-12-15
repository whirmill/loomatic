"""Attachment downloads."""
from __future__ import annotations

import fnmatch
import http.client
import os
import tempfile
from collections.abc import Iterable
from pathlib import Path
from typing import Any

from .base import AppBase
from .config import (
    CDN_HOSTS, DOWNLOAD_DEADLINE_S, MAX_RATE_LIMIT_RETRIES, MAX_RATE_LIMIT_WAIT_S, MAX_SERVER_RETRIES,
    SNOWFLAKE, USER_AGENT,
)
from .errors import DiscordError, UsageError
from .format import safe_filename, unique_filename
from .transport import cdn_url_allowed


class Attachments(AppBase):
    def cmd_attachments(self) -> None:
        """Download messages' attachments into an empty --out directory (a read: no --yes; --dry-run lists them)."""
        out_dir = Path(self.args.out).expanduser()
        if out_dir.exists():
            if not out_dir.is_dir():
                raise UsageError(f"--out {out_dir} exists and is not a directory")
            if any(out_dir.iterdir()):
                raise UsageError(f"--out {out_dir} is not empty; give a new or empty directory")
        ids = list(dict.fromkeys(self.args.messages))
        bad = [i for i in ids if not SNOWFLAKE.fullmatch(i)]
        if bad:
            raise UsageError(f"not a message id: {', '.join(bad)}")
        channel = self.client.channel(self.args.channel, self.args.guild)
        messages = [self.client.request("GET", f"/channels/{channel['id']}/messages/{i}") for i in ids]
        patterns = [p.strip().lower() for p in self.args.type or []]
        entries: list[dict[str, Any]] = []
        sources: dict[int, str] = {}
        taken: set[str] = set()
        for message in messages:
            for attachment in message.get("attachments") or []:
                content_type = (attachment.get("content_type") or "").split(";")[0].strip().lower()
                size = attachment.get("size")
                entry: dict[str, Any] = {"message_id": message["id"], "attachment_id": attachment.get("id"),
                                         "filename": attachment.get("filename"), "size": size,
                                         "content_type": content_type or None, "path": None}
                if self.args.show_url:
                    entry.update(url=attachment.get("url"), proxy_url=attachment.get("proxy_url"))
                source = next((u for u in (attachment.get("url"), attachment.get("proxy_url")) if cdn_url_allowed(u)), None)
                if patterns and not any(fnmatch.fnmatchcase(content_type, p) for p in patterns):
                    entry.update(status="skipped", reason=f"content type {content_type or 'unknown'} does not match --type")
                elif isinstance(size, int) and size > self.args.max_bytes:
                    entry.update(status="refused", reason=f"{size} bytes is over --max-bytes {self.args.max_bytes}")
                elif source is None:
                    entry.update(status="refused", reason="not an https URL on " + " or ".join(sorted(CDN_HOSTS)))
                else:
                    name = unique_filename(safe_filename(attachment.get("filename") or "",
                                                         f"attachment-{attachment.get('id')}"), taken)
                    entry.update(path=str(out_dir / name), status="would save" if self.args.dry_run else "pending")
                    sources[len(entries)] = source
                entries.append(entry)
        if not self.args.dry_run:
            out_dir.mkdir(mode=0o700, parents=True, exist_ok=True)
            root = out_dir.resolve()
            for index, source in sources.items():
                entry = entries[index]
                target = root / Path(entry["path"]).name
                if target.parent != root:  # safe_filename makes this impossible; never write outside --out
                    raise DiscordError(f"refusing to write outside {root}")
                try:
                    entry["size"] = self.download(source, target)
                    entry.update(status="saved", path=str(target))
                except DiscordError as error:
                    entry.update(status="failed", reason=str(error), path=None)
        lines = []
        for entry in entries:
            what = f"{entry['size']} bytes  {entry['content_type'] or 'unknown type'}  message {entry['message_id']}"
            if entry["status"] in ("saved", "would save"):
                lines.append(f"{entry['status']} {entry['path']}  {what}")
            else:
                lines.append(f"{entry['status']} {entry['filename']}  {what}: {entry['reason']}")
            lines += [f"  {key}: {entry[key]}" for key in ("url", "proxy_url") if entry.get(key)]
        self.emit({"out_dir": str(out_dir), "dry_run": self.args.dry_run, "attachments": entries},
                  lines or [f"no attachments in message {', '.join(ids)}"])
        unsaved = [e for e in entries if e["status"] in ("refused", "failed")]
        if unsaved:
            raise DiscordError(f"{len(unsaved)} attachment(s) not saved: "
                               + "; ".join(f"{e['filename']}: {e['reason']}" for e in unsaved))

    def download(self, url: str, target: Path) -> int:
        """Stream one CDN file to a temp file in target's directory, then rename it. No bot token is sent."""
        limit = self.args.max_bytes
        limited = server = 0
        deadline = self.client.clock() + DOWNLOAD_DEADLINE_S
        while True:
            status, headers, chunks = self.fetch(url, {"User-Agent": USER_AGENT})
            try:
                if status == 429:
                    limited += 1
                    try:
                        retry = float(headers.get("retry-after", "1"))
                    except ValueError:
                        retry = 1.0
                    if limited > MAX_RATE_LIMIT_RETRIES or retry > MAX_RATE_LIMIT_WAIT_S:
                        raise DiscordError(f"the CDN rate limited the download (retry after {retry:.0f} s)")
                    self.client.sleep(retry)
                    continue
                if status >= 500 and server < MAX_SERVER_RETRIES:
                    server += 1
                    self.client.sleep(min(2.0 ** server, 8.0))
                    continue
                if not 200 <= status < 300:
                    raise DiscordError(f"CDN HTTP {status}" + (" (the signed URL may have expired)" if status in (401, 403, 404) else ""))
                length = headers.get("content-length", "")
                if length.isdigit() and int(length) > limit:
                    raise DiscordError(f"{length} bytes is over --max-bytes {limit}")
                return self._stream(chunks, target, limit, deadline)
            finally:
                close = getattr(chunks, "close", None)
                if close:
                    close()

    def _stream(self, chunks: Iterable[bytes], target: Path, limit: int, deadline: float) -> int:
        fd, temp = tempfile.mkstemp(prefix=".part-", dir=target.parent)
        try:
            total = 0
            with os.fdopen(fd, "wb") as handle:
                for chunk in chunks:
                    total += len(chunk)
                    if total > limit:
                        raise DiscordError(f"stopped past --max-bytes {limit}; the partial file was deleted")
                    if self.client.clock() > deadline:
                        raise DiscordError(f"the download took over {DOWNLOAD_DEADLINE_S:.0f} s; the partial file was deleted")
                    handle.write(chunk)
            if target.exists():
                raise DiscordError(f"{target} appeared during the download; not overwritten")
            os.replace(temp, target)
            return total
        except (OSError, http.client.HTTPException) as error:
            raise DiscordError(f"download failed: {error}") from None
        finally:
            if os.path.exists(temp):
                os.unlink(temp)
