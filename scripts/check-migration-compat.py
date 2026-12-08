#!/usr/bin/env python3
"""EXC-906: refuse a migration the previous release cannot run against.

During an upgrade, and after a rollback, the old binary runs on the new schema. So a migration
may only use shapes known to be safe for it (the allowlist below). Anything else needs a comment
on its own line directly before the ONE statement it covers:

    -- old-binary-safe: <reason, 10+ characters>
        for an addition that needs care and breaks nothing the old release does: a backfill, a
        function, a trigger, a DO block that only adds, or a column default that rewrites the table
        (a lock and downtime, not a compatibility problem).

    -- contract-step: <reason, 10+ characters>
        for a change the old release cannot run against: any DROP, RENAME, type change, new
        constraint, DELETE, TRUNCATE. The file must then raise the compatibility floor, so an older
        binary refuses to start on the schema instead of failing on it:

        INSERT INTO schema_compat (min_binary_migration) VALUES (<1..this version>)
          ON CONFLICT (id) DO UPDATE SET min_binary_migration =
          GREATEST(schema_compat.min_binary_migration, EXCLUDED.min_binary_migration);

That is the only way schema_compat may be written. contract-step also covers anything
old-binary-safe does.

Usage: check-migration-compat.py FILE.up.sql...   (exit 1 on a violation)
"""
import os
import re
import sys
from collections import namedtuple

MARKER = re.compile(r"(contract-step|old-binary-safe):\s*(.*)$", re.IGNORECASE)
MIN_REASON = 10
CONTRACT, OLD, FORBIDDEN = "contract", "old", "forbidden"
FLOOR_FORM = re.compile(
    r"^INSERT INTO SCHEMA_COMPAT \(MIN_BINARY_MIGRATION\) VALUES \((\d+)\) "
    r"ON CONFLICT \(ID\) DO UPDATE SET MIN_BINARY_MIGRATION = "
    r"GREATEST\(SCHEMA_COMPAT\.MIN_BINARY_MIGRATION, EXCLUDED\.MIN_BINARY_MIGRATION\)$"
)
REWRITE = "rewrites the table under ACCESS EXCLUSIVE: a lock and downtime, not a compatibility problem"
SAFE_STATEMENT = re.compile(
    r"^(?:CREATE (?:GLOBAL |LOCAL )?(?:TEMP |TEMPORARY |UNLOGGED )?TABLE\b"
    r"|CREATE INDEX\b"
    r"|CREATE SEQUENCE\b"
    r"|CREATE FUNCTION\b"
    r"|CREATE (?:SCHEMA|EXTENSION) IF NOT EXISTS\b"
    r"|COMMENT ON\b"
    r"|GRANT\b"
    r"|SET LOCAL LOCK_TIMEOUT\b)"
)
ADDITIVE_STATEMENT = re.compile(
    r"^(?:UPDATE\b|INSERT INTO\b|DO\b|CREATE OR REPLACE (?:FUNCTION|PROCEDURE|VIEW)\b|CREATE (?:PROCEDURE|VIEW|TYPE|POLICY)\b"
    r"|CREATE (?:OR REPLACE )?(?:CONSTRAINT )?TRIGGER\b|CREATE UNIQUE INDEX\b)"
)
BODY_WORDS = re.compile(
    r"\b(?:ALTER|EXECUTE|REVOKE|DROP|TRUNCATE|RENAME|GRANT)\b|\bCREATE\b(?!\s+(?:DOMAIN|TYPE)\b)|\b(?:FORMAT|CHR)\s*\(", re.IGNORECASE
)
DROP_TRIGGER_STATEMENT = re.compile(r"^DROP TRIGGER (?:IF EXISTS )?(\S+) ON ([\w.]+)$")
CREATE_TRIGGER_STATEMENT = re.compile(r"^CREATE (?:OR REPLACE )?(?:CONSTRAINT )?TRIGGER (\S+) .*?\bON ([\w.]+)")
CODE_BODY = re.compile(r"^(?:DO\b|CREATE (?:OR REPLACE )?(?:FUNCTION|PROCEDURE)\b)")
CREATE_TABLE = re.compile(r"^CREATE (?:GLOBAL |LOCAL )?(TEMP |TEMPORARY )?(?:UNLOGGED )?TABLE (?:IF NOT EXISTS )?([\w.]+)")
RENAME_TABLE = re.compile(r"^ALTER TABLE (?:IF EXISTS )?(?:ONLY )?[\w.]+ RENAME TO ([\w.]+)$")
UNIQUE_INDEX = re.compile(r"^CREATE UNIQUE INDEX (?:CONCURRENTLY )?(?:IF NOT EXISTS )?\S+ ON (?:ONLY )?([\w.]+)")
ALTER_TABLE = re.compile(r"^ALTER TABLE (?:IF EXISTS )?(?:ONLY )?([\w.]+) (.*)$")
ADD_COLUMN = re.compile(r"^ADD (?:COLUMN )?(?:IF NOT EXISTS )?(\w+) (.*)$")
SET_NOT_NULL = re.compile(r"^ALTER (?:COLUMN )?(\w+) SET NOT NULL$")
COLUMN_EXTRAS = re.compile(r"\b(?:CHECK|UNIQUE|PRIMARY|REFERENCES|GENERATED|EXCLUDE)\b")
CONSTRAINT_ADD = re.compile(r"^ADD (?:CONSTRAINT|PRIMARY|UNIQUE|CHECK|FOREIGN|EXCLUDE)\b")
SERIAL_TYPE = re.compile(r"^(?:SMALL|BIG)?SERIAL\b")
SAFE_DEFAULT = re.compile(
    r"^(?:'S'|[-+]?\d+(?:\.\d+)?|TRUE|FALSE|NULL|NOW\(\)|CURRENT_TIMESTAMP)"
    r"(?:::\w+(?: \w+)?(?:\(\d+(?:,\d+)?\))?(?:\[\])?)?$"
)
NULL_DEFAULT = re.compile(r"^NULL\b")

Statement = namedtuple("Statement", "start end text body")
Mark = namedtuple("Mark", "kind reason")
Context = namedtuple("Context", "names added new_tables created_triggers existing_tables")


def scan(sql):
    """Split sql into statements with comments, strings, quoted names and $$ bodies neutralised.

    Returns (statements, markers, names): statements carry their first and last line, the text
    (literals replaced by 'S') and the contents of every string and $$ body kept apart; markers
    maps the line of a marker comment to a Mark; names maps the qidN placeholders standing in for
    quoted identifiers to their text.
    """
    statements, markers, names = [], {}, {}
    state = {"out": [], "bodies": [], "line": 1, "start": None}
    i, size = 0, len(sql)

    def emit(text):
        if text.strip() and state["start"] is None:
            state["start"] = state["line"]
        state["out"].append(text)

    def newline(count=1):
        state["line"] += count

    def finish():
        text = " ".join("".join(state["out"]).split())
        if text:
            statements.append((state["start"], state["line"], text, tuple(state["bodies"])))
        state.update(out=[], bodies=[], start=None)

    while i < size:
        char = sql[i]
        if sql.startswith("--", i):
            end = sql.find("\n", i)
            end = size if end < 0 else end
            found = MARKER.search(sql[i:end])
            if found:
                markers[state["line"]] = Mark(found.group(1).lower(), found.group(2).strip())
            i = end
        elif sql.startswith("/*", i):
            depth, i = 1, i + 2
            while i < size and depth:
                if sql.startswith("/*", i):
                    depth, i = depth + 1, i + 2
                elif sql.startswith("*/", i):
                    depth, i = depth - 1, i + 2
                else:
                    if sql[i] == "\n":
                        newline()
                    i += 1
            state["out"].append(" ")
        elif char == "'":
            escaped = i > 0 and sql[i - 1] in "eE" and (i < 2 or not re.match(r"\w", sql[i - 2]))
            if escaped and state["out"] and state["out"][-1].endswith(("e", "E")):
                state["out"][-1] = state["out"][-1][:-1]
            i += 1
            content_start = i
            while i < size:
                if escaped and sql[i] == "\\":
                    if sql[i + 1 : i + 2] == "\n":
                        newline()
                    i += 2
                elif sql.startswith("''", i):
                    i += 2
                elif sql[i] == "'":
                    state["bodies"].append(sql[content_start:i].replace("''", "'"))
                    i += 1
                    break
                else:
                    if sql[i] == "\n":
                        newline()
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
                    if sql[i] == "\n":
                        newline()
                    name.append(sql[i])
                    i += 1
            token = "qid%d" % len(names)
            names[token] = "".join(name).lower()
            emit(token)
        elif char == "$" and (tag := re.match(r"\$(?:[A-Za-z_]\w*)?\$", sql[i:])) and (i == 0 or not re.match(r"\w", sql[i - 1])):
            opener = tag.group(0)
            close = sql.find(opener, i + len(opener))
            body_end = size if close < 0 else close
            state["bodies"].append(sql[i + len(opener) : body_end])
            end = size if close < 0 else close + len(opener)
            count = sql.count("\n", i, end)
            if count:
                newline(count)
            i = end
            emit("'S'")
        elif char == ";":
            finish()
            i += 1
        else:
            if char == "\n":
                newline()
            emit(char)
            i += 1
    finish()
    return [Statement(*parts) for parts in statements], markers, names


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
    joined = ".".join(names.get(part.lower(), part) for part in name.split(".")).lower()
    return joined.removeprefix("public.")


def worst(*verdicts):
    """The strictest of several (kind, why) verdicts; None is safe."""
    for kind in (FORBIDDEN, CONTRACT, OLD):
        for verdict in verdicts:
            if verdict and verdict[0] == kind:
                return verdict
    return None


def add_column_verdict(definition):
    """Returns (verdict, has_safe_default) for the part of ADD COLUMN after the name."""
    if SERIAL_TYPE.match(definition):
        return (OLD, "a serial column " + REWRITE), False
    if COLUMN_EXTRAS.search(definition):
        return (CONTRACT, "a constraint on the new column can refuse writes the old release makes"), False
    default = re.search(r"\bDEFAULT (.+?)(?= NOT NULL\b| NULL\b|$)", definition)
    expression = default.group(1).strip() if default else None
    not_null = re.search(r"\bNOT NULL\b", definition) is not None
    if expression and not SAFE_DEFAULT.match(expression):
        return (OLD, "a default other than a literal, now() or CURRENT_TIMESTAMP " + REWRITE), False
    has_default = expression is not None and not NULL_DEFAULT.match(expression)
    if not_null and not has_default:
        return (CONTRACT, "a NOT NULL column without a default breaks the old release's inserts"), False
    return None, has_default


def alter_table_verdict(statement, names, added):
    head = ALTER_TABLE.match(statement)
    if not head:
        return CONTRACT, "an ALTER TABLE that is not an added column"
    table = resolve(head.group(1), names)
    verdicts = []
    for action in split_top_level(head.group(2), ","):
        column = ADD_COLUMN.match(action)
        if column and not CONSTRAINT_ADD.match(action):
            verdict, has_default = add_column_verdict(column.group(2))
            added[(table, resolve(column.group(1), names))] = has_default
            verdicts.append(verdict)
            continue
        not_null = SET_NOT_NULL.match(action)
        if not_null and added.get((table, resolve(not_null.group(1), names))):
            continue
        verdicts.append((CONTRACT, "this ALTER TABLE action breaks, renames or constrains what the old release uses"))
    return worst(*verdicts)


def same_file_table(pattern, text, ctx):
    """Whether the statement is on a table this file creates: the pattern's last group is it."""
    found = pattern.match(text)
    return bool(found) and resolve(found.group(found.lastindex), ctx.names) in ctx.new_tables


def body_texts(bodies, depth=0):
    """The code inside bodies with comments, strings and quoted names neutralised, nested bodies
    included. Strings stay out of the way; EXECUTE is what makes a string run."""
    texts = []
    for body in bodies:
        statements, _, _ = scan(body)
        for statement in statements:
            texts.append(statement.text)
            if depth < 4:
                texts.extend(body_texts(statement.body, depth + 1))
    return texts


def code_body_verdict(statement):
    """A DO block or function that uses DDL or dynamic SQL (ALTER, DROP, TRUNCATE, RENAME, REVOKE,
    GRANT, CREATE other than DOMAIN and TYPE, EXECUTE, format(, chr() cannot be told from a breaking change by reading it. Plain DML
    (INSERT, UPDATE, DELETE) is a backfill in a DO block and runs only when a function is called."""
    header = re.sub(r"^CREATE (?:OR REPLACE )?", "", statement.text, flags=re.IGNORECASE)
    code = [header] + body_texts(statement.body)
    found = sorted({word.group(0).upper() for text in code for word in BODY_WORDS.finditer(text)})
    if found:
        return CONTRACT, "the body uses %s, which this check cannot tell from a breaking change" % ", ".join(found)
    return None


def table_verdict(text, ctx):
    created = CREATE_TABLE.match(text)
    name = resolve(created.group(2), ctx.names)
    if not created.group(1) and name not in ctx.existing_tables:
        ctx.new_tables.add(name)


def classify(statement, ctx):
    """None if the statement is safe on its own, else (kind, why)."""
    text = statement.text.upper()
    if "SCHEMA_COMPAT" in text or "SCHEMA_COMPAT" in " ".join(statement.body).upper():
        if FLOOR_FORM.match(text):
            return CONTRACT, "raises the compatibility floor"
        if text.startswith("CREATE TABLE"):
            return None
        return FORBIDDEN, "schema_compat is written only by the exact INSERT ... GREATEST(...) form (OPERATOR.md 7.1)"
    if CREATE_TABLE.match(text):
        table_verdict(text, ctx)
        return None
    if text.startswith("ALTER TABLE"):
        return alter_table_verdict(text, ctx.names, ctx.added)
    if CODE_BODY.match(text):
        verdict = code_body_verdict(statement)
        if verdict:
            return verdict
    dropped = DROP_TRIGGER_STATEMENT.match(text)
    if dropped:
        pair = (resolve(dropped.group(1), ctx.names), resolve(dropped.group(2), ctx.names))
        if pair in ctx.created_triggers:
            return OLD, "drops a trigger this file creates again, same name and table"
        return CONTRACT, "drops a trigger that this file does not create again"
    if same_file_table(UNIQUE_INDEX, text, ctx) or same_file_table(CREATE_TRIGGER_STATEMENT, text, ctx):
        return None
    if SAFE_STATEMENT.match(text):
        return None
    if ADDITIVE_STATEMENT.match(text):
        return OLD, "an addition the old release must be able to live with"
    return CONTRACT, "a statement the old release may not run against"


def earlier_tables(path):
    """Tables created by migrations numbered below this one in the same directory."""
    version, tables = file_version(path), set()
    directory = os.path.dirname(path) or "."
    for name in sorted(os.listdir(directory)):
        found = re.match(r"(\d+)_.*\.up\.sql$", name)
        if not found or version is None or int(found.group(1)) >= version:
            continue
        with open(os.path.join(directory, name), encoding="utf-8") as handle:
            statements, _, names = scan(handle.read())
        for statement in statements:
            text = statement.text.upper()
            created, renamed = CREATE_TABLE.match(text), RENAME_TABLE.match(text)
            if created and not created.group(1):
                tables.add(resolve(created.group(2), names))
            elif renamed:
                tables.add(resolve(renamed.group(1), names))
    return tables


def file_triggers(statements, names):
    pairs = set()
    for statement in statements:
        found = CREATE_TRIGGER_STATEMENT.match(statement.text.upper())
        if found:
            pairs.add((resolve(found.group(1), names), resolve(found.group(2), names)))
    return pairs


def file_version(path):
    found = re.match(r"(\d+)_", os.path.basename(path))
    return int(found.group(1)) if found else None


def covering_mark(statement, markers, previous_end):
    mark = markers.get(statement.start - 1)
    if mark is None or statement.start - 1 <= previous_end:
        return None
    return mark if len(mark.reason) >= MIN_REASON else None


def statement_problem(path, statement, verdict, mark):
    where = "%s:%d" % (path, statement.start)
    shown = statement.text[:100]
    if verdict[0] == FORBIDDEN:
        return "%s: %s: %s" % (where, verdict[1], shown)
    if mark is None:
        return "%s: %s; put '-- %s: <reason, %d+ characters>' on the line before this statement: %s" % (
            where, verdict[1], "contract-step" if verdict[0] == CONTRACT else "old-binary-safe", MIN_REASON, shown)
    if verdict[0] == CONTRACT and mark.kind != "contract-step":
        return "%s: %s; old-binary-safe is not enough, this needs contract-step: %s" % (where, verdict[1], shown)
    return None


def file_problems(path):
    with open(path, encoding="utf-8") as handle:
        statements, markers, names = scan(handle.read())
    version = file_version(path)
    ctx = Context(names, {}, set(), file_triggers(statements, names), earlier_tables(path))
    found, contract, floors, previous_end = [], False, [], 0
    for statement in statements:
        verdict = classify(statement, ctx)
        mark = covering_mark(statement, markers, previous_end)
        previous_end = statement.end
        if verdict is None:
            continue
        problem = statement_problem(path, statement, verdict, mark)
        if problem:
            found.append(problem)
            continue
        if mark.kind == "contract-step":
            contract = True
        floor = FLOOR_FORM.match(statement.text.upper())
        if floor:
            floors.append(int(floor.group(1)))
    in_range = [n for n in floors if version is not None and 1 <= n <= version]
    if contract and not in_range:
        found.append("%s: a contract step must raise the compatibility floor to a number from 1 to this migration's own version (%s) with the INSERT ... GREATEST(...) form" % (path, version))
    if len(in_range) != len(floors):
        found.append("%s: the compatibility floor must be a number from 1 to this migration's own version (%s)" % (path, version))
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
