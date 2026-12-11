#!/usr/bin/env python3
"""loomatic_paths: the knobs read only their LOOMATIC_ names, and a managed CLI shim is one this bootstrap wrote.

The names these had before the project was renamed from dotfiles (DOTFILES_<NAME>, a shim header "by dotfiles
bootstrap") are no longer read: a knob set only under its former name is unset, and such a shim is not ours (the
install refuses to overwrite it rather than taking it over)."""
from __future__ import annotations

import unittest

import loomatic_paths


class LoomaticPathsTests(unittest.TestCase):
    def test_a_knob_is_read_under_its_loomatic_name_only(self) -> None:
        self.assertEqual(loomatic_paths.knob_name("PROBE_TIMEOUT"), "LOOMATIC_PROBE_TIMEOUT")
        self.assertEqual(loomatic_paths.knob("PROBE_TIMEOUT", {"LOOMATIC_PROBE_TIMEOUT": "5"}),
                         ("LOOMATIC_PROBE_TIMEOUT", "5"))
        for environ in ({}, {"LOOMATIC_PROBE_TIMEOUT": ""}, {"DOTFILES_PROBE_TIMEOUT": "5"}):
            with self.subTest(environ=environ):
                self.assertIsNone(loomatic_paths.knob("PROBE_TIMEOUT", environ))
                self.assertIsNone(loomatic_paths.knob_value("PROBE_TIMEOUT", environ))

    def test_a_managed_shim_is_one_this_bootstrap_wrote(self) -> None:
        for kind in ("Pi", "browser"):
            with self.subTest(kind=kind):
                header = loomatic_paths.shim_header(kind)
                self.assertTrue(loomatic_paths.is_managed_shim(header + "exec node cli \"$@\"\n", kind))
                self.assertTrue(loomatic_paths.is_managed_shim(header))
                self.assertFalse(loomatic_paths.is_managed_shim(header, "other"))
                former = header.replace("by loomatic bootstrap.", "by dotfiles bootstrap.")
                self.assertFalse(loomatic_paths.is_managed_shim(former, kind))
        self.assertFalse(loomatic_paths.is_managed_shim("#!/bin/sh\nexec node cli\n"))


if __name__ == "__main__":
    unittest.main()
