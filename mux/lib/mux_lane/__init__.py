"""The lane engine (`herdr-lane`, and `lane` on either backend): `herdr/bin/herdr-lane` and mux_rex/lane.py run
cli.main.

Installed as ~/.local/lib/mux/mux_lane (mux component). The modules it imports sit beside it in the mux library,
the directory its caller put on sys.path: the neutral helpers (mux_shared) and the Herdr backend's library
(herdr_shared for the Herdr backend and remote lanes, herdr_events for event waits).
"""
