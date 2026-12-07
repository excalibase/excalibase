"""Finds a change among the events a watcher published, one JSON event a line.

    bus_events.py <file> <operation> <collection> [<field> <value>]

Exits 0 when the file holds a change of that operation (INSERT, UPDATE,
DELETE) on that collection and, when a field is named, one of its documents
(an update carries the old and the new) holds that value in that field.
Lines that are no event are passed over. Standard library only.
"""
import json
import sys


def documents(event):
    data = event.get("data")
    parsed = json.loads(data) if isinstance(data, str) and data else data
    if not isinstance(parsed, dict):
        return []
    if str(event.get("type", "")).upper() == "UPDATE":
        return [image for image in (parsed.get("old"), parsed.get("new")) if isinstance(image, dict)]
    return [parsed]


def matches(line, operation, collection, wanted):
    try:
        event = json.loads(line)
        if not isinstance(event, dict):
            return False
        if str(event.get("type", "")).upper() != operation.upper() or event.get("table") != collection:
            return False
        if not wanted:
            return True
        field, value = wanted
        return any(image.get(field) == value for image in documents(event))
    except ValueError:
        return False


def main():
    path, operation, collection = sys.argv[1:4]
    wanted = sys.argv[4:6]
    with open(path, encoding="utf-8", errors="replace") as events:
        found = any(matches(line, operation, collection, wanted) for line in events)
    sys.exit(0 if found else 1)


if __name__ == "__main__":
    main()
