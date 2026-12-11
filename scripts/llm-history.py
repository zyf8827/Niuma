#!/usr/bin/env python3
"""Filter the server's private model call history and emit matching JSONL."""

import argparse
import gzip
import hashlib
import json
import re
import sys
import zlib
from pathlib import Path


def restore_request(directory, ref):
    def read_block(key):
        if not isinstance(key, str) or not re.fullmatch(r"[a-f0-9]{64}", key):
            raise ValueError("invalid request block reference")
        raw = (directory / "blocks" / (key + ".json")).read_bytes()
        if hashlib.sha256(raw).hexdigest() != key:
            raise ValueError(f"request block hash mismatch: {key}")
        return json.loads(raw)

    request = read_block(ref["shape"])
    messages = []
    for item in ref["messages"]:
        message = read_block(item["body"])
        if "parts" in item:
            message["content"] = [read_block(key) for key in item["parts"]]
        messages.append(message)
    request["messages"] = messages
    return json.dumps(request, ensure_ascii=False, separators=(",", ":"))


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--dir", type=Path, default=Path("data/llm_history"))
    parser.add_argument("--ticket", help="ticket number or internal ticket ID")
    parser.add_argument("--role", help="agent role, such as ticket, dispatcher or curator")
    parser.add_argument("--run", help="agent run ID")
    parser.add_argument("--call", help="logical model call ID")
    parser.add_argument("--since", help="first UTC date (YYYY-MM-DD)")
    parser.add_argument("--until", help="last UTC date (YYYY-MM-DD)")
    parser.add_argument("--full", action="store_true", help="include request and response bodies")
    args = parser.parse_args()
    if not any((args.ticket, args.role, args.run, args.call)):
        parser.error("specify at least one of --ticket, --role, --run or --call")
    matched = False
    # Each record is one gzip member; files written before that are plain JSONL and stay readable.
    paths = sorted(
        (*args.dir.glob("????-??-??.jsonl"), *args.dir.glob("????-??-??.jsonl.gz")),
        key=lambda p: (p.name[:10], p.name),
    )
    for path in paths:
        date = path.name[:10]
        if (args.since and date < args.since) or (args.until and date > args.until):
            continue
        opener = gzip.open if path.name.endswith(".gz") else open
        try:
            with opener(path, "rt", encoding="utf-8") as history:
                for number, line in enumerate(history, 1):
                    try:
                        record = json.loads(line)
                    except json.JSONDecodeError:
                        print(f"{path}:{number}: skipped invalid JSON", file=sys.stderr)
                        continue
                    if args.ticket and args.ticket not in (record.get("ticket_number"), record.get("ticket_id")):
                        continue
                    if (
                        (args.role and args.role != record.get("role"))
                        or (args.run and args.run != record.get("run_id"))
                        or (args.call and args.call != record.get("call_id"))
                    ):
                        continue
                    if not args.full:
                        record.pop("request", None)
                        record.pop("request_ref", None)
                        record.pop("response", None)
                    elif "request_ref" in record:
                        try:
                            record["request"] = restore_request(args.dir, record.pop("request_ref"))
                        except (OSError, ValueError, TypeError, KeyError) as err:
                            print(f"{path}:{number}: cannot restore request: {err}", file=sys.stderr)
                            return 2
                    print(json.dumps(record, ensure_ascii=False))
                    matched = True
        except (EOFError, gzip.BadGzipFile, zlib.error, OSError) as err:
            print(f"{path}: stopped reading truncated or unreadable file: {err}", file=sys.stderr)
    if not matched:
        print("No matching model call records.", file=sys.stderr)
    return 0 if matched else 1


if __name__ == "__main__":
    sys.exit(main())
