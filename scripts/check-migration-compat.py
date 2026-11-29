#!/usr/bin/env python3
"""EXC-906: refuse a migration the previous release cannot run against.

During an upgrade, and after a rollback, the old binary runs on the new schema.
So a migration may only expand: it must not drop or rename a column or table, or
add a NOT NULL column without a default, or make a column NOT NULL. A migration
that must do one of these is a contract step, shipped one release after the code
stopped depending on the old shape, and says so with a line:

    -- contract-step: <why this is safe now>

Usage: check-migration-compat.py FILE.up.sql...   (exit 1 on a violation)
"""
import re
import sys

MARKER = re.compile(r"^\s*--\s*contract-step:[ \t]*\S", re.IGNORECASE | re.MULTILINE)
ALTER_TABLE = re.compile(r"\bALTER\s+TABLE\b")
SAFE_DROPS = ("CONSTRAINT", "DEFAULT", "NOT", "IDENTITY", "EXPRESSION")


def strip_comments(sql):
    sql = re.sub(r"/\*.*?\*/", " ", sql, flags=re.DOTALL)
    return re.sub(r"--[^\n]*", " ", sql)


def split_top_level(text, separator):
    parts, depth, current = [], 0, []
    for char in text:
        if char == "(":
            depth += 1
        elif char == ")":
            depth -= 1
        if char == separator and depth == 0:
            parts.append("".join(current))
            current = []
        else:
            current.append(char)
    parts.append("".join(current))
    return parts


def action_problem(action):
    action = " ".join(action.split())
    drop = re.match(r"DROP\s+(?:COLUMN\s+)?(?:IF\s+EXISTS\s+)?(\w+)", action)
    if drop and drop.group(1) not in SAFE_DROPS:
        return "drops a column"
    if re.match(r"RENAME\s+(?!CONSTRAINT\b)", action):
        return "renames a column or table"
    if re.search(r"\bSET\s+NOT\s+NULL\b", action):
        return "makes a column NOT NULL"
    if re.match(r"ADD\s+(?!CONSTRAINT\b|PRIMARY\b|UNIQUE\b|CHECK\b|FOREIGN\b)", action) and re.search(
        r"\bNOT\s+NULL\b", action
    ) and not re.search(r"\b(DEFAULT|GENERATED)\b", action):
        return "adds a NOT NULL column without a default"
    return None


def statement_problems(statement):
    statement = " ".join(statement.upper().split())
    problems = []
    if re.match(r"DROP\s+TABLE\b", statement):
        problems.append("drops a table")
    if ALTER_TABLE.match(statement):
        head = re.match(r"ALTER\s+TABLE\s+(?:IF\s+EXISTS\s+)?(?:ONLY\s+)?\S+\s*(.*)", statement)
        for action in split_top_level(head.group(1), ",") if head else []:
            problem = action_problem(action)
            if problem:
                problems.append(problem)
    return problems


def file_problems(path):
    with open(path, encoding="utf-8") as handle:
        sql = handle.read()
    if MARKER.search(sql):
        return []
    found = []
    for statement in split_top_level(strip_comments(sql), ";"):
        for problem in statement_problems(statement):
            found.append("%s: %s: %s" % (path, problem, " ".join(statement.split())[:100]))
    return found


def main(paths):
    problems = [line for path in paths for line in file_problems(path)]
    for line in problems:
        print(line, file=sys.stderr)
    if problems:
        print(
            "A migration must be backward compatible (expand/contract, OPERATOR.md). "
            "If this is a contract step, add the line: -- contract-step: <why this is safe now>",
            file=sys.stderr,
        )
        return 1
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
