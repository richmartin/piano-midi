"""The Go server (server/internal/catalogue) reads the composers from files its gen.py writes out
of catalogue_data and shelf_data. Those files are committed, so a change to the tables here has to
be carried over: this fails until gen.py has been run again."""

import importlib.util
import os

import pytest

GEN = os.path.join(os.path.dirname(__file__), "..", "..", "server", "internal", "catalogue", "gen.py")


def test_the_go_servers_copies_of_the_tables_are_up_to_date():
    if not os.path.exists(GEN):
        pytest.skip("no Go server beside this pianod")
    spec = importlib.util.spec_from_file_location("catalogue_gen", GEN)
    gen = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(gen)
    for path, want in gen.outputs().items():
        assert os.path.exists(path), f"{path} is missing: run python3 server/internal/catalogue/gen.py"
        with open(path, encoding="utf-8") as f:
            assert f.read() == want, f"{path} is stale: run python3 server/internal/catalogue/gen.py"
