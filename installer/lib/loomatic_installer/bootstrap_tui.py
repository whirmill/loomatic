#!/usr/bin/env python3
"""The interactive curses selector of the bootstrap. bootstrap.py (beside it) re-exports every name here."""
from __future__ import annotations

import argparse
import curses
import sys
import textwrap
from typing import Any

from runner import BootstrapError
from loomatic_paths import knob_value


class SelectionAborted(BootstrapError):
    pass


# The TUI's mux backend question (`m`), in its cycle order: unset first, so it is never forced.
MUX_BACKEND_CYCLE: tuple[str | None, ...] = (None, "rex", "herdr")
MUX_BACKEND_TEXT = (
    "Mux backend: this machine's multiplexer outside a Rex or Herdr session (inside one, the session decides) and "
    "the one backend it installs: a choice selects its component (the other stays opt-in). m cycles not set / rex / "
    "herdr; not set installs no backend (later: install --mux-backend rex|herdr).",
    "On Linux, Herdr is the local terminal UI and Rex a server you drive from the Rex app or CLI.",
)


class BootstrapTUI:
    COLOR_BANNER = 1
    COLOR_SELECTED = 2
    COLOR_READY = 3
    COLOR_ACCENT = 4
    COLOR_MUTED = 5
    COLOR_WARNING = 6

    def __init__(
        self,
        *,
        items: list[dict[str, Any]],
        component_defaults: list[str],
        dependency_defaults: list[str],
        context: dict[str, str],
        offer_mux_backend: bool = False,
    ) -> None:
        self.items = items
        self.component_defaults = set(component_defaults)
        self.dependency_defaults = set(dependency_defaults)
        self.selected = set(component_defaults) | set(dependency_defaults)
        self.context = context
        self.index = 0
        self.applied = False
        self.use_colors = False
        # Offered only while the home sets no backend; the caller writes it only when mux stays selected.
        self.offer_mux_backend = offer_mux_backend
        self.mux_backend: str | None = None
        self._backend_selected_by_choice: str | None = None  # the backend component the choice put in the selection

    def run(self) -> tuple[list[str], list[str]]:
        curses.wrapper(self._run)
        if not self.applied:
            raise SelectionAborted("Bootstrap selection aborted")
        return (
            [item["name"] for item in self.items if item["section"] == "component" and item["name"] in self.selected],
            [item["name"] for item in self.items if item["section"] == "dependency" and item["name"] in self.selected],
        )

    def _run(self, stdscr) -> tuple[list[str], list[str]]:
        curses.curs_set(0)
        stdscr.keypad(True)
        self._init_colors()
        while True:
            stdscr.erase()
            height, width = stdscr.getmaxyx()
            if height < 24 or width < 88:
                message = "Resize terminal to at least 88x24 for the bootstrap TUI."
                stdscr.addnstr(0, 0, message, max(1, width - 1))
                stdscr.refresh()
                key = stdscr.getch()
                if key in (27, ord("q"), ord("Q")):
                    return
                continue
            self._draw(stdscr, height, width)
            stdscr.refresh()
            key = stdscr.getch()
            if key in (curses.KEY_UP, ord("k")):
                self.index = max(0, self.index - 1)
            elif key in (curses.KEY_DOWN, ord("j")):
                self.index = min(len(self.items) - 1, self.index + 1)
            elif key in (curses.KEY_NPAGE,):
                self.index = min(len(self.items) - 1, self.index + 8)
            elif key in (curses.KEY_PPAGE,):
                self.index = max(0, self.index - 8)
            else:
                self.select_key(key)
            if key in (10, 13, curses.KEY_ENTER):
                self.applied = True
                return
            elif key in (ord("q"), ord("Q"), 27):
                return

    def _init_colors(self) -> None:
        if not curses.has_colors():
            return
        curses.start_color()
        curses.use_default_colors()
        curses.init_pair(self.COLOR_BANNER, curses.COLOR_BLACK, curses.COLOR_CYAN)
        curses.init_pair(self.COLOR_SELECTED, curses.COLOR_BLACK, curses.COLOR_GREEN)
        curses.init_pair(self.COLOR_READY, curses.COLOR_GREEN, -1)
        curses.init_pair(self.COLOR_ACCENT, curses.COLOR_CYAN, -1)
        curses.init_pair(self.COLOR_MUTED, curses.COLOR_BLUE, -1)
        curses.init_pair(self.COLOR_WARNING, curses.COLOR_YELLOW, -1)
        self.use_colors = True

    def _attr(self, color_id: int, fallback: int = 0) -> int:
        if self.use_colors:
            return curses.color_pair(color_id)
        return fallback

    def select_key(self, key: int) -> None:
        """The selection keys: a all, n none, d/r defaults, c components, t tools, m the mux backend, Space the current
        item. A change that drops the chosen backend's component drops the choice too (reconcile_mux_backend)."""
        if key in (ord("a"), ord("A")):
            self.selected = {item["name"] for item in self.items}
        elif key in (ord("n"), ord("N")):
            self.selected.clear()
        elif key in (ord("d"), ord("D"), ord("r"), ord("R")):
            self.selected = set(self.component_defaults) | set(self.dependency_defaults)
        elif key in (ord("c"), ord("C")):
            self.selected = set(self.component_defaults)
        elif key in (ord("t"), ord("T")):
            self.selected = set(self.dependency_defaults)
        elif key in (ord("m"), ord("M")):
            self.cycle_mux_backend()
            return
        elif key == ord(" "):
            self._toggle_current()
        else:
            return
        self.reconcile_mux_backend()

    def reconcile_mux_backend(self) -> None:
        """After a selection change: a backend choice whose component left the selection (or with mux deselected) is
        dropped, so Enter never writes a backend the install does not bring (one backend per machine, #239)."""
        components = {item["name"] for item in self.items if item["section"] == "component"}
        if self.mux_backend is not None and ("mux" not in self.selected
                                             or (self.mux_backend in components and self.mux_backend not in self.selected)):
            self.mux_backend = None
        if self._backend_selected_by_choice not in self.selected:
            self._backend_selected_by_choice = None

    def cycle_mux_backend(self) -> None:
        """m: not set, rex, herdr, then not set again; only when offered and the mux component is selected."""
        if not self.offer_mux_backend or "mux" not in self.selected:
            return
        position = MUX_BACKEND_CYCLE.index(self.mux_backend)
        self.mux_backend = MUX_BACKEND_CYCLE[(position + 1) % len(MUX_BACKEND_CYCLE)]
        # One backend per machine: the choice selects its backend's component, and takes back the one it selected
        # before (a component selected otherwise stays).
        if self._backend_selected_by_choice is not None:
            self.selected.discard(self._backend_selected_by_choice)
            self._backend_selected_by_choice = None
        components = {item["name"] for item in self.items if item["section"] == "component"}
        if self.mux_backend in components and self.mux_backend not in self.selected:
            self.selected.add(self.mux_backend)
            self._backend_selected_by_choice = self.mux_backend

    def mux_backend_lines(self) -> list[str]:
        """The Plan panel's lines on the choice: none unless offered with mux selected."""
        if not self.offer_mux_backend or "mux" not in self.selected:
            return []
        chosen = self.mux_backend or "not set (m to choose; nothing is written, no backend installed)"
        return ["", f"Mux backend outside sessions: {chosen}", *MUX_BACKEND_TEXT]

    def _toggle_current(self) -> None:
        name = self.items[self.index]["name"]
        if name in self.selected:
            self.selected.remove(name)
        else:
            self.selected.add(name)

    def _draw(self, stdscr, height: int, width: int) -> None:
        banner = f" LOOMATIC CONTROL CENTER  [{self.context['os']} / {self.context['package_manager'] or 'manual'}] "
        stdscr.addnstr(0, 0, banner.ljust(width - 1), width - 1, self._attr(self.COLOR_BANNER, curses.A_REVERSE | curses.A_BOLD))

        summary = (
            f"components {self._count_selected('component')}/{self._count_total('component')}  "
            f"tools {self._count_selected('dependency')}/{self._count_total('dependency')}  "
            f"ready {self._count_ready_dependencies()}"
        )
        if self.mux_backend_lines():
            summary += f"  mux backend {self.mux_backend or 'not set'} (m)"
        stdscr.addnstr(1, 0, summary.ljust(width - 1), width - 1, self._attr(self.COLOR_MUTED, curses.A_DIM))

        split = max(38, width // 2)
        detail_height = max(10, height // 2)
        self._draw_box(stdscr, 2, 0, height - 4, split, "Selection Matrix")
        self._draw_box(stdscr, 2, split, detail_height, width - split, "Inspector")
        self._draw_box(stdscr, 2 + detail_height, split, height - 4 - detail_height, width - split, "Plan")

        self._draw_list(stdscr, 3, 1, height - 6, split - 2)
        self._draw_details(stdscr, 3, split + 1, detail_height - 2, width - split - 2)
        self._draw_plan(stdscr, 3 + detail_height, split + 1, height - 6 - detail_height, width - split - 2)

        footer = "j/k move  PgUp/PgDn page  Space toggle  d/r defaults  c config-only  t tools-only  a all  n none  Enter apply  q cancel"
        if self.offer_mux_backend:
            footer = footer.replace("  Enter apply", "  m mux backend  Enter apply")
        stdscr.addnstr(height - 1, 0, footer.ljust(width - 1), width - 1, self._attr(self.COLOR_BANNER, curses.A_REVERSE))

    def _draw_box(self, stdscr, y: int, x: int, height: int, width: int, title: str) -> None:
        stdscr.addch(y, x, "+")
        stdscr.hline(y, x + 1, ord("-"), max(0, width - 2))
        stdscr.addch(y, x + width - 1, "+")
        for row in range(y + 1, y + height - 1):
            stdscr.addch(row, x, "|")
            stdscr.addch(row, x + width - 1, "|")
        stdscr.addch(y + height - 1, x, "+")
        stdscr.hline(y + height - 1, x + 1, ord("-"), max(0, width - 2))
        stdscr.addch(y + height - 1, x + width - 1, "+")
        stdscr.addnstr(y, x + 2, f"[ {title} ]", max(1, width - 4), self._attr(self.COLOR_ACCENT, curses.A_BOLD))

    def _draw_list(self, stdscr, y: int, x: int, height: int, width: int) -> None:
        row = y
        last_section = None
        last_group = None
        for item_index, item in enumerate(self.items):
            section = item["section"]
            group = item["group"]
            if section != last_section and row < y + height:
                label = f"{section.upper()}"
                stdscr.addnstr(row, x, label.ljust(width), width, self._attr(self.COLOR_ACCENT, curses.A_BOLD))
                row += 1
                last_section = section
                last_group = None
            if group != last_group and row < y + height:
                stdscr.addnstr(row, x, f"  [{group}]".ljust(width), width, self._attr(self.COLOR_MUTED, curses.A_DIM))
                row += 1
                last_group = group
            if row >= y + height:
                break

            marker = "[x]" if item["name"] in self.selected else "[ ]"
            status = f" <{item['status']}>" if item["status"] else ""
            prefix = ">" if item_index == self.index else " "
            label = f"{prefix} {marker} {item['display_name']}{status}"
            attr = curses.A_BOLD if item_index == self.index else curses.A_NORMAL
            if item["name"] in self.selected:
                attr |= self._attr(self.COLOR_SELECTED)
            elif item["status"] == "ready":
                attr |= self._attr(self.COLOR_READY)
            stdscr.addnstr(row, x, label.ljust(width), width, attr)
            row += 1

    def _draw_details(self, stdscr, y: int, x: int, height: int, width: int) -> None:
        item = self.items[self.index]
        lines = [
            item["display_name"],
            "",
            item["description"],
            "",
            f"Section: {item['section']}",
            f"Group: {item['group']}",
            f"Strategy: {item['strategy']}",
            f"Selected: {'yes' if item['name'] in self.selected else 'no'}",
        ]
        if item["status"]:
            lines.append(f"Detected on host: {item['status']}")
        for meta_line in item.get("meta", []):
            lines.append(meta_line)
        if item.get("consequences"):
            lines.extend(["", "Consequences:"])
            for consequence in item["consequences"]:
                lines.extend(textwrap.wrap(f"- {consequence}", width=max(10, width - 1)) or [f"- {consequence}"])
        if item.get("targets"):
            lines.extend(["", "Targets:"])
            for target in item["targets"]:
                lines.extend(textwrap.wrap(target, width=max(10, width - 1)) or [target])
        if item.get("backup_targets"):
            lines.extend(["", "Backup targets:"])
            for target in item["backup_targets"]:
                lines.extend(textwrap.wrap(target, width=max(10, width - 1)) or [target])

        for offset, line in enumerate(lines[:height], start=0):
            stdscr.addnstr(y + offset, x, line.ljust(width), width, curses.A_NORMAL if offset else curses.A_BOLD)

    def _draw_plan(self, stdscr, y: int, x: int, height: int, width: int) -> None:
        current = self.items[self.index]
        component_names = [item["name"] for item in self.items if item["section"] == "component" and item["name"] in self.selected]
        dependency_names = [item["name"] for item in self.items if item["section"] == "dependency" and item["name"] in self.selected]
        lines = [
            f"Current focus: {current['display_name']}",
            f"Selected components: {', '.join(component_names) if component_names else 'none'}",
            f"Selected tools: {', '.join(dependency_names) if dependency_names else 'none'}",
            "",
            "Impact snapshot:",
            f"- managed Codex sections: {', '.join(sorted(self._selected_codex_sections())) or 'none'}",
            f"- dependency installs queued: {self._count_missing_selected_dependencies()}",
            f"- ready tools already detected: {self._count_ready_dependencies()}",
            f"- backup targets in scope: {self._count_backup_targets()}",
            "",
            "Operator note:",
            "- Enter applies exactly this plan.",
            "- d restores the recommended workstation profile.",
            "- c or t isolate either configs or toolchain.",
        ]
        # Right after the selection: a short Plan panel (88x24) still shows the choice.
        extra = [part for text in self.mux_backend_lines()[1:] for part in textwrap.wrap(text, width=max(10, width - 1))]
        lines[3:3] = extra
        for offset, line in enumerate(lines[:height], start=0):
            attr = curses.A_BOLD if offset in {0, 4 + len(extra), 8 + len(extra)} else curses.A_NORMAL
            if "queued" in line:
                attr |= self._attr(self.COLOR_WARNING)
            stdscr.addnstr(y + offset, x, line.ljust(width), width, attr)

    def _count_selected(self, section: str) -> int:
        return sum(1 for item in self.items if item["section"] == section and item["name"] in self.selected)

    def _count_total(self, section: str) -> int:
        return sum(1 for item in self.items if item["section"] == section)

    def _count_ready_dependencies(self) -> int:
        return sum(1 for item in self.items if item["section"] == "dependency" and item["status"] == "ready")

    def _count_missing_selected_dependencies(self) -> int:
        return sum(
            1
            for item in self.items
            if item["section"] == "dependency" and item["name"] in self.selected and item["status"] != "ready"
        )

    def _count_backup_targets(self) -> int:
        return sum(
            len(item.get("backup_targets", []))
            for item in self.items
            if item["section"] == "component" and item["name"] in self.selected
        )

    def _selected_codex_sections(self) -> set[str]:
        sections: set[str] = set()
        for item in self.items:
            if item["section"] != "component" or item["name"] not in self.selected:
                continue
            sections.update(item.get("managed_sections", []))
        return sections


def should_launch_tui(args: argparse.Namespace) -> bool:
    if args.yes:
        return False
    if args.packages is not None or args.dependencies is not None:
        return False
    if knob_value("PACKAGES") or knob_value("DEPENDENCIES"):
        return False
    return sys.stdin.isatty() and sys.stdout.isatty()
