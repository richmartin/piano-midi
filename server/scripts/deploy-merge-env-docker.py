#!/usr/bin/env python3
"""
Merge deploy payload into .env.docker on the server.

Environment:
  REMOTE_GARDENER  — repo root on server (directory containing .env.docker)
  REMOTE_APP       — alias accepted as a fallback
  REMOTE_DIR       — older alias accepted as a fallback
  MERGE_JSON_B64   — base64-encoded JSON object of KEY -> value strings

Used by deploy.sh; not for interactive use.
"""
from __future__ import annotations

import base64
import json
import os
import re
import sys
from pathlib import Path


def fmt_val(v: str | None) -> str:
    v = "" if v is None else str(v)
    if v == "":
        return ""
    if re.search(r"[\s#]", v) or '"' in v or "'" in v or "\\" in v:
        return '"' + v.replace("\\", "\\\\").replace('"', '\\"') + '"'
    return v


def set_keys(text: str, updates: dict[str, str]) -> str:
    for key, val in updates.items():
        line = f"{key}={fmt_val(val)}"
        pat = re.compile(rf"(?m)^[ \t]*{re.escape(key)}[ \t]*=.*$")
        if pat.search(text):
            text = pat.sub(line, text, count=1)
        else:
            if text and not text.endswith("\n"):
                text += "\n"
            text += line + "\n"
    return text


def main() -> int:
    root = (
        os.environ.get("REMOTE_GARDENER")
        or os.environ.get("REMOTE_APP")
        or os.environ.get("REMOTE_DIR")
        or ""
    ).strip()
    b64 = os.environ.get("MERGE_JSON_B64", "").strip()
    if not root or not b64:
        print("ERROR: REMOTE_GARDENER (or REMOTE_APP/REMOTE_DIR) and MERGE_JSON_B64 must be set", file=sys.stderr)
        return 1
    try:
        raw = base64.standard_b64decode(b64)
        payload = json.loads(raw.decode("utf-8"))
    except (ValueError, json.JSONDecodeError) as e:
        print("ERROR: invalid MERGE_JSON_B64:", e, file=sys.stderr)
        return 1
    if not isinstance(payload, dict) or not payload:
        return 0
    path = Path(root) / ".env.docker"
    if not path.is_file():
        print(
            "ERROR: .env.docker missing; create it (e.g. from .env.example.docker) before deploy.",
            file=sys.stderr,
        )
        return 1
    text = path.read_text(encoding="utf-8", errors="replace")
    str_payload = {str(k): str(v) if v is not None else "" for k, v in payload.items()}
    path.write_text(set_keys(text, str_payload), encoding="utf-8")
    for key, val in str_payload.items():
        if key == "ZEUS_TOKEN":
            print(f"    wrote {key} ({len(val)} characters)")
        else:
            print(f"    wrote {key}={val!r}")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
