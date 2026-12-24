#!/usr/bin/env python3
"""Loads gitea-db.sql from a dump into a new SQLite database: load-dump.py gitea-db.sql gitea.db

sqlite3 can do the same from version 3.50 on. Older ones, like in Ubuntu 24.04, lack unistr().
"""
import re
import sqlite3
import sys


def unistr(text):
    return re.sub(r"\\(\\|u[0-9a-f]{4})", lambda m: "\\" if m[1] == "\\" else chr(int(m[1][1:], 16)), text)


if len(sys.argv) != 3:
    sys.exit(__doc__)
db = sqlite3.connect(sys.argv[2], isolation_level=None)
db.create_function("unistr", 1, unistr, deterministic=True)
if db.execute("SELECT count(*) FROM sqlite_master").fetchone()[0]:
    sys.exit(f"{sys.argv[2]} is not empty")
statement = ""
try:
    db.execute("BEGIN")
    with open(sys.argv[1], encoding="utf-8", newline="") as dump:
        for line in dump:
            statement += line
            if line.rstrip().endswith(";") and sqlite3.complete_statement(statement):
                db.execute(statement)
                statement = ""
    if statement.strip():
        db.execute(statement)
    db.execute("COMMIT")
except (sqlite3.Error, UnicodeDecodeError) as err:
    sys.exit(f"{sys.argv[1]}: {err}")
