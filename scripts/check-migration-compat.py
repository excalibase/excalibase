#!/usr/bin/env python3
"""EXC-906: refuse a migration the previous release cannot run against.

During an upgrade, and after a rollback, the old binary runs on the new schema. So a migration
may only use shapes known to be safe for it (the allowlist below). Anything else is a contract
step: it needs a line directly before the statement,

    -- contract-step: <why this is safe now, at least 10 characters>

and the file must raise the compatibility floor to its own version, so an older binary refuses
to start on the schema instead of failing on it:

    INSERT INTO schema_compat (min_binary_migration) VALUES (<this version>) ON CONFLICT ...;

Usage: check-migration-compat.py FILE.up.sql...   (exit 1 on a violation)
"""
import os
import re
import sys

MARKER = re.compile(r"contract-step:\s*(.*)$", re.IGNORECASE)
MIN_REASON = 10
FLOOR_INSERT = re.compile(r"^INSERT INTO SCHEMA_COMPAT\b.*?\bVALUES\s*\(\s*(\d+)\s*\)")
SAFE_STATEMENT = re.compile(
    r"^(?:CREATE (?:GLOBAL |LOCAL )?(?:TEMP |TEMPORARY |UNLOGGED )?TABLE\b"
    r"|CREATE INDEX\b"
    r"|CREATE SEQUENCE\b"
    r"|CREATE (?:SCHEMA|EXTENSION) IF NOT EXISTS\b"
    r"|COMMENT ON\b"
    r"|GRANT\b)"
)
ALTER_TABLE = re.compile(r"^ALTER TABLE (?:IF EXISTS )?(?:ONLY )?([\w.]+) (.*)$")
ADD_COLUMN = re.compile(r"^ADD (?:COLUMN )?(?:IF NOT EXISTS )?(\w+) (.*)$")
SET_NOT_NULL = re.compile(r"^ALTER (?:COLUMN )?(\w+) SET NOT NULL$")
COLUMN_EXTRAS = re.compile(r"\b(?:CHECK|UNIQUE|PRIMARY|REFERENCES|GENERATED|EXCLUDE)\b")
CONSTRAINT_ADD = re.compile(r"^ADD (?:CONSTRAINT|PRIMARY|UNIQUE|CHECK|FOREIGN|EXCLUDE)\b")
SAFE_DEFAULT = re.compile(
    r"^(?:'S'|[-+]?\d+(?:\.\d+)?|TRUE|FALSE|NULL|NOW\(\)|CURRENT_TIMESTAMP|GEN_RANDOM_UUID\(\))"
    r"(?:::\w+(?: \w+)?(?:\(\d+(?:,\d+)?\))?(?:\[\])?)?$"
)


def scan(sql):
    """Split sql into statements with comments, strings, quoted names and $$ bodies neutralised.

    Returns (statements, markers, names): statements is a list of (start_line, text), markers maps
    a line number to the contract-step reason written there, names maps the qidN placeholders
    standing in for quoted identifiers to their lowercased text.
    """
    statements, markers, names = [], {}, {}
    out, line, start, i, size = [], 1, None, 0, len(sql)

    def emit(text):
        nonlocal start
        if start is None and text.strip():
            start = line
        out.append(text)

    while i < size:
        char = sql[i]
        if sql.startswith("--", i):
            end = sql.find("\n", i)
            end = size if end < 0 else end
            found = MARKER.search(sql[i:end])
            if found:
                markers[line] = found.group(1).strip()
            i = end
        elif sql.startswith("/*", i):
            depth, i = 1, i + 2
            while i < size and depth:
                if sql.startswith("/*", i):
                    depth, i = depth + 1, i + 2
                elif sql.startswith("*/", i):
                    depth, i = depth - 1, i + 2
                else:
                    line += sql[i] == "\n"
                    i += 1
            out.append(" ")
        elif char == "'":
            escaped = i > 0 and sql[i - 1] in "eE" and (i < 2 or not re.match(r"\w", sql[i - 2]))
            if escaped and out and out[-1].endswith(("e", "E")):
                out[-1] = out[-1][:-1]
            i += 1
            while i < size:
                if escaped and sql[i] == "\\":
                    line += sql[i + 1 : i + 2] == "\n"
                    i += 2
                elif sql.startswith("''", i):
                    i += 2
                elif sql[i] == "'":
                    i += 1
                    break
                else:
                    line += sql[i] == "\n"
                    i += 1
            emit("'S'")
        elif char == '"':
            i += 1
            name = []
            while i < size:
                if sql.startswith('""', i):
                    name.append('"')
                    i += 2
                elif sql[i] == '"':
                    i += 1
                    break
                else:
                    line += sql[i] == "\n"
                    name.append(sql[i])
                    i += 1
            token = "qid%d" % len(names)
            names[token] = "".join(name).lower()
            emit(token)
        elif char == "$" and (tag := re.match(r"\$(?:[A-Za-z_]\w*)?\$", sql[i:])) and (i == 0 or not re.match(r"\w", sql[i - 1])):
            close = sql.find(tag.group(0), i + len(tag.group(0)))
            close = size if close < 0 else close + len(tag.group(0))
            line += sql.count("\n", i, close)
            i = close
            emit("'S'")
        elif char == ";":
            text = " ".join("".join(out).split())
            if text:
                statements.append((start, text))
            out, start, i = [], None, i + 1
        else:
            line += char == "\n"
            emit(char)
            i += 1
    text = " ".join("".join(out).split())
    if text:
        statements.append((start, text))
    return statements, markers, names


def split_top_level(text, separator):
    parts, depth, current = [], 0, []
    for char in text:
        depth += char == "("
        depth -= char == ")"
        if char == separator and depth == 0:
            parts.append("".join(current))
            current = []
        else:
            current.append(char)
    parts.append("".join(current))
    return [part.strip() for part in parts]


def resolve(name, names):
    return ".".join(names.get(part.lower(), part) for part in name.split(".")).lower()


def safe_add_column(definition):
    if COLUMN_EXTRAS.search(definition):
        return False
    not_null = re.search(r"\bNOT NULL\b", definition) is not None
    found = re.search(r"\bDEFAULT (.+?)(?= NOT NULL\b| NULL\b|$)", definition)
    if found and not SAFE_DEFAULT.match(found.group(1).strip()):
        return False
    if not not_null:
        return True
    return bool(found) and found.group(1).strip() != "NULL"


def safe_alter_table(statement, names, added):
    head = ALTER_TABLE.match(statement)
    if not head:
        return False
    table = resolve(head.group(1), names)
    for action in split_top_level(head.group(2), ","):
        column = ADD_COLUMN.match(action)
        if column and not CONSTRAINT_ADD.match(action):
            added.add((table, resolve(column.group(1), names)))
            if not safe_add_column(column.group(2)):
                return False
            continue
        not_null = SET_NOT_NULL.match(action)
        if not_null and (table, resolve(not_null.group(1), names)) in added:
            continue
        return False
    return True


def is_safe(statement, names, added):
    upper = statement.upper()
    if upper.startswith("ALTER TABLE"):
        return safe_alter_table(upper, names, added)
    return SAFE_STATEMENT.match(upper) is not None


def file_version(path):
    found = re.match(r"(\d+)_", os.path.basename(path))
    return int(found.group(1)) if found else None


def file_problems(path):
    with open(path, encoding="utf-8") as handle:
        statements, markers, names = scan(handle.read())
    version, added, found, contract = file_version(path), set(), [], False
    floors = []
    for start, statement in statements:
        if is_safe(statement, names, added):
            continue
        reason = markers.get(start - 1, "")
        if len(reason) < MIN_REASON:
            found.append("%s:%d: needs '-- contract-step: <reason, %d+ characters>' on the line before: %s" % (path, start, MIN_REASON, statement[:100]))
            continue
        contract = True
        floor = FLOOR_INSERT.match(statement.upper())
        if floor:
            floors.append(int(floor.group(1)))
    if contract and (version is None or version not in floors):
        found.append("%s: a contract step must raise the compatibility floor to this migration's own version: INSERT INTO schema_compat (min_binary_migration) VALUES (%s) ..." % (path, version))
    return found


def main(paths):
    problems = [line for path in paths for line in file_problems(path)]
    for line in problems:
        print(line, file=sys.stderr)
    if problems:
        print("A migration must be backward compatible (expand/contract, OPERATOR.md 7.1).", file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
