"""Herdr's event bus for the herdr-* helpers: one subscription on the API socket.

The herdr CLI has no events command; `events.subscribe` is a socket request
(newline-delimited JSON). A subscription answers `subscription_started`, then
streams `{"event": ..., "data": {...}}` messages until the socket closes. Used
instead of polling: a helper subscribes, checks the current state once (the
state may have changed before the subscription started), then reacts to events
only. Verified against herdr 0.9.5 (API protocol 22):

- `pane.agent_status_changed` (needs pane_id) fires on every agent state change;
- `pane.updated` fires when a pane's foreground process changes;
- `pane.exited` / `pane.closed` fire when a pane's shell exits or it is closed;
- `pane.output_matched` (pane_id, source, match) fires once, on the first match,
  existing output included.

Installed as ~/.local/lib/herdr/herdr_events.py. A script imports it from
<script dir>/../lib (repository: herdr/lib) or <script dir>/../lib/herdr
(installed: ~/.local/bin -> ~/.local/lib/herdr) and falls back to its earlier
behavior when the module or the socket is missing.
"""
from __future__ import annotations

import json
import os
import select
import socket
import time
from pathlib import Path

PROTOCOL_ERRORS = (OSError, ValueError)


class EventsUnavailable(Exception):
    """No socket, a server without the method, or a dropped connection."""


def socket_path() -> Path | None:
    """The socket of the session this process runs in (Herdr sets it in every pane)."""
    named = os.environ.get("HERDR_SOCKET_PATH")
    if named:
        return Path(named)
    default = Path.home() / ".config/herdr/herdr.sock"
    return default if default.exists() else None


class Subscription:
    """`with Subscription([...]) as events: events.next(timeout_s)`."""

    def __init__(self, subscriptions: list[dict], path: Path | None = None, connect_timeout: float = 5) -> None:
        path = path or socket_path()
        if not path:
            raise EventsUnavailable("no Herdr socket (HERDR_SOCKET_PATH unset)")
        self._buffer = b""
        self._waker = None
        try:
            self._socket = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
            self._socket.settimeout(connect_timeout)
            self._socket.connect(str(path))
            request = {"id": f"herdr-events-{os.getpid()}", "method": "events.subscribe",
                       "params": {"subscriptions": subscriptions}}
            self._socket.sendall((json.dumps(request) + "\n").encode())
            answer = self._read(connect_timeout)
        except PROTOCOL_ERRORS as error:
            self.close()
            raise EventsUnavailable(f"events.subscribe: {error}") from None
        if answer is None or (answer.get("result") or {}).get("type") != "subscription_started":
            self.close()
            code = ((answer or {}).get("error") or {}).get("code") or "no answer"
            raise EventsUnavailable(f"events.subscribe refused ({code})")

    def __enter__(self) -> Subscription:
        return self

    def __exit__(self, *_: object) -> None:
        self.close()

    def close(self) -> None:
        sock = getattr(self, "_socket", None)
        if sock:
            sock.close()
            self._socket = None

    def wake_on(self, waker: object) -> None:
        """Let `waker` (an object with fileno() and clear(), such as a self-pipe another thread writes to) end
        a next() at once, with no event: the caller looks at what woke it. Events still queued stay queued."""
        self._waker = waker

    def _read(self, timeout: float) -> dict | None:
        """The next message, or None when `timeout` seconds pass without one (or the waker is set)."""
        deadline = time.monotonic() + timeout
        while b"\n" not in self._buffer:
            left = deadline - time.monotonic()
            if left <= 0:
                return None
            if self._waker is not None:
                ready = select.select([self._socket, self._waker], [], [], left)[0]
                if self._waker in ready:
                    self._waker.clear()
                    return None
                if not ready:
                    return None
            self._socket.settimeout(left)
            try:
                chunk = self._socket.recv(65536)
            except socket.timeout:
                return None
            if not chunk:
                raise ConnectionError("the Herdr server closed the event stream")
            self._buffer += chunk
        line, self._buffer = self._buffer.split(b"\n", 1)
        return json.loads(line)

    def next(self, timeout: float) -> dict | None:
        """The next event as {"event": name, "data": {...}}, or None at the timeout."""
        deadline = time.monotonic() + max(0.0, timeout)
        while True:
            try:
                message = self._read(max(0.0, deadline - time.monotonic()))
            except PROTOCOL_ERRORS as error:
                raise EventsUnavailable(str(error)) from None
            if message is None or "event" in message:
                return message  # anything else is a stray response: skip it


def pane_of(event: dict) -> str | None:
    """The pane an event is about (`pane.updated` nests it under data.pane)."""
    data = event.get("data") or {}
    return data.get("pane_id") or (data.get("pane") or {}).get("pane_id")
