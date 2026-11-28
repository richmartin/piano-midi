"""Correcting a misread bar: pianod's side of the bar editor.

The editing itself (the bar grammar both ways, splicing one measure's bytes into the score) is
Saxy's `barpencil`, a Go program built from the saxy repo (image/build-barpencil.sh) and installed beside
pianod: one implementation, shared by the two apps, owned and tested there. pianod only asks it.

  stdin   {"op": "measure", musicxml, part, n}             -> {part, number, meter, staves[], musicxml, loses?[]}
          {"op": "preview", musicxml, part, n, staves[]}   -> the same shape, for the bar as typed
          {"op": "rewrite", musicxml, part, n, staves[]}   -> {musicxml, bar: {that shape}}
  exit 0 done; 1 refused, with {"error": {"code", "message"}} on stdout; anything else is a fault.
  codes: bad_bar (the typing: the message is for the person, shown as it is), bad_ref (no such
  part or bar), bar_unwritable (a length the grammar has no word for), bad_score.
"""

from __future__ import annotations

import json
import os
import shlex
import shutil
import subprocess

# beside pianod's own programs (pianod/bin), where image/build-barpencil.sh puts it before a deploy
BIN = shlex.split(os.environ.get("BARPENCIL", "")) or [
    os.path.join(os.path.dirname(os.path.dirname(os.path.abspath(__file__))), "bin", "barpencil")]
TIMEOUT = 20


class BarError(ValueError):
    """barpencil refused: .code says which kind, the message is its own words."""

    def __init__(self, code: str, message: str):
        super().__init__(message)
        self.code = code


def installed() -> bool:
    return bool(shutil.which(BIN[0]))


def ask(op: str, **fields) -> dict:
    try:
        done = subprocess.run(BIN, input=json.dumps({"op": op, **fields}).encode(), capture_output=True,
                              timeout=TIMEOUT)
    except FileNotFoundError:
        raise OSError("the bar editor isn't installed on this piano (no barpencil)") from None
    except subprocess.TimeoutExpired:
        raise OSError("the bar editor took too long") from None
    try:
        out = json.loads(done.stdout or b"null")
    except ValueError:
        out = None
    if done.returncode == 1 and isinstance(out, dict) and isinstance(out.get("error"), dict):
        raise BarError(str(out["error"].get("code") or "refused"), str(out["error"].get("message") or "refused"))
    if done.returncode != 0 or not isinstance(out, dict):
        raise OSError("the bar editor failed: " + (done.stderr.decode("utf-8", "replace").strip()[:200]
                                                        or f"exit {done.returncode}"))
    return out
