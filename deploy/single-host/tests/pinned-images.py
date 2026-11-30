"""EXC-910: every image the single-host install names is pinned by digest.

A tag moves: the same compose file would run different bytes on the next pull, and a registry
account that is taken over can push a hostile image under a tag it already holds.

    python3 pinned-images.py            every *.sh, *.yaml and *.yml under deploy/single-host, tests/ apart
    python3 pinned-images.py FILE...    just these

An image is read from three places: an `image:` or `*_IMAGE(S)` key (YAML or shell), the image
argument of `docker|podman run|create|pull`, and any reference to a well-known registry. Quotes,
spacing and `${VAR:-default}` are looked through, and what a default resolves to must be pinned. A
bare `${VAR}` with nothing behind it is refused: whatever it holds is unchecked. An optional image
whose default is empty (`${X_IMAGE:-}`) names nothing and is allowed in an environment value.

The platform's own images (provisioning, studio, auth, graphql) are built and published by this
project's release, which names them `:${TAG:-<semver>}` here; the release is where they are pinned.
Any other tag on them, `latest` included, is refused.
"""
import pathlib
import re
import sys

FIRST_PARTY = ("excalibase/provisioning", "excalibase/studio", "excalibase/excalibase-auth", "excalibase/excalibase-graphql")
RELEASE_TAG = re.compile(r":\$\{TAG:-\d+\.\d+\.\d+\}$")
DIGEST = re.compile(r"@sha256:[0-9a-f]{64}$")
VARIABLE = re.compile(r"^\$\{([A-Za-z_][A-Za-z0-9_]*)(?:(:-|:\+|-|\+)(.*))?\}$", re.S)
KEY = re.compile(r"^\s*(?:-\s+)?(?:export\s+)?([A-Za-z0-9_.-]*image(?:s)?)\s*[:=]\s*(.*)$", re.I)
REGISTRY_REFERENCE = re.compile(
    r"(?<![\w./-])(?:docker\.io|ghcr\.io|quay\.io|gcr\.io|registry\.k8s\.io|mcr\.microsoft\.com)/[a-z0-9][a-z0-9._/-]*"
    r"(?::[A-Za-z0-9_][A-Za-z0-9._-]*)?(?:@sha256:[0-9a-f]+)?")
ENGINE_COMMAND = re.compile(r"^(?:docker|podman|nerdctl|\S*/docker|\S*/podman|\S*/nerdctl|\$\{?(?:DOCKER|ENGINE|podman_api|COMPOSE)\}?)$")
BOOLEAN_FLAGS = {"--rm", "-d", "--detach", "-i", "-t", "-it", "-ti", "--interactive", "--tty", "--init", "--privileged",
                 "--read-only", "-q", "--quiet", "--no-healthcheck", "--all-tags", "--sig-proxy", "--oom-kill-disable"}


def strip_quotes(text):
    text = text.strip()
    while len(text) >= 2 and text[0] == text[-1] and text[0] in "\"'":
        text = text[1:-1].strip()
    return text


def value_of(raw):
    """What follows a key: no trailing comment, no anchor, no quotes."""
    raw = re.split(r"\s#", raw, maxsplit=1)[0].strip()
    raw = re.sub(r"^&[\w-]+\s+", "", raw)
    return strip_quotes(raw)


def problems_in_reference(ref):
    """The reasons one image reference is not pinned; none when it is."""
    if ref.startswith("*"):
        return []  # a YAML alias: the anchor it names is checked where it is written
    head, slash, last = ref.rpartition("/")
    name = head + slash + re.split(r"[:@]", last, maxsplit=1)[0]
    bare = re.sub(r"^(?:docker\.io/)?(?:library/)?", "", name)
    if bare in FIRST_PARTY:
        return [] if RELEASE_TAG.search(ref) else [f"{ref}: a platform image is named only by the release tag :${{TAG:-x.y.z}}"]
    if "$" in ref:
        return [f"{ref}: names a variable the check cannot resolve"]
    if not DIGEST.search(ref):
        return [f"{ref}: not pinned by @sha256 digest"]
    return []


def problems_in_value(value, optional_empty):
    """Resolve ${VAR:-default} and comma lists down to references, and check each."""
    value = value.strip()
    match = VARIABLE.match(value)
    if match:
        _, operator, default = match.groups()
        if operator is None:
            return [f"{value}: a bare variable, whatever it holds is not checked"]
        if default == "":
            return [] if optional_empty else [f"{value}: an image with nothing behind the variable"]
        return problems_in_value(default, optional_empty)
    if value == "":
        return [] if optional_empty else ["an empty image"]
    found = []
    for item in re.split(r",(?![^{]*\})", value):
        item = strip_quotes(item)
        nested = VARIABLE.match(item)
        found += problems_in_value(item, optional_empty) if nested else problems_in_reference(item) if item else []
    return found


GLOBAL_FLAGS_WITH_VALUE = {"--context", "-c", "--config", "-H", "--host", "-l", "--log-level", "--tlscacert", "--tlscert", "--tlskey",
                           "--url", "--connection", "--identity", "--remote", "--namespace", "-n", "--address", "-a", "--cni-path"}
VERBS = {"run", "create", "pull"}
OBJECT_COMMANDS = {"container", "image"}


def verb_index(words, engine):
    """The index of run|create|pull after the engine word, past its global flags and a `container`/`image` subcommand."""
    index = engine + 1
    while index < len(words):
        word = words[index]
        if word.startswith("-"):
            index += 2 if word in GLOBAL_FLAGS_WITH_VALUE else 1
        elif word in OBJECT_COMMANDS:
            index += 1
        else:
            return index if word in VERBS else None
    return None


def image_after_command(words):
    """The image argument of `run|create|pull`, or None when there is no such command."""
    for engine, word in enumerate(words):
        if not ENGINE_COMMAND.match(strip_quotes(word)):
            continue
        verb = verb_index(words, engine)
        if verb is None:
            continue
        rest = iter(words[verb + 1:])
        for argument in rest:
            if argument.startswith("-"):
                short_with_value = len(argument) == 2 and argument in ("-e", "-v", "-p", "-u", "-w", "-l", "-h", "-m", "-c")
                long_with_value = argument.startswith("--") and "=" not in argument and argument not in BOOLEAN_FLAGS
                if short_with_value or long_with_value:
                    next(rest, None)
                continue
            return argument
    return None


FLOW_KEY = re.compile(r"(?:(?<!\$)\{|,)\s*([A-Za-z0-9_.-]*image(?:s)?)\s*:\s*", re.I)


def flow_values(code):
    """The value of every image key inside a YAML flow mapping, up to its closing , or }."""
    for match in FLOW_KEY.finditer(code):
        depth, end = 0, len(code)
        for position in range(match.end(), len(code)):
            char = code[position]
            if char == "{":
                depth += 1
            elif char == "}" and depth == 0 or char == "," and depth == 0:
                end = position
                break
            elif char == "}":
                depth -= 1
        yield code[match.end():end]


def logical_lines(text):
    """Shell lines with their backslash continuations joined."""
    pending, start = "", 0
    for number, line in enumerate(text.splitlines(), 1):
        if not pending:
            start = number
        if line.rstrip().endswith("\\"):
            pending += line.rstrip()[:-1] + " "
            continue
        yield start, pending + line
        pending = ""
    if pending:
        yield start, pending


def check_text(text):
    """(line number, reason) for every image in text that is not pinned."""
    found = []
    lines = list(logical_lines(text))
    for position, (number, line) in enumerate(lines):
        if line.lstrip().startswith("#"):
            continue
        code = re.split(r"\s#", line, maxsplit=1)[0]
        key = KEY.match(code)
        if key and key.group(2).strip() in (">", ">-", ">+", "|", "|-", "|+") and position + 1 < len(lines):
            # A block scalar: the image is on the next line.
            key = KEY.match(f"{key.group(1)}: {lines[position + 1][1].strip()}")
        if key:
            found += [(number, reason) for reason in problems_in_value(value_of(key.group(2)), optional_empty=not line.lstrip().startswith(("image:", "- image:")))]
        for flowed in flow_values(code):
            found += [(number, reason) for reason in problems_in_value(value_of(flowed), optional_empty=False)]
        argument = image_after_command(code.split())
        if argument is not None:
            found += [(number, reason) for reason in problems_in_value(strip_quotes(argument), optional_empty=False)]
        for reference in REGISTRY_REFERENCE.finditer(code):
            if key and reference.group(0) in key.group(2):
                continue  # already read as the key's value
            if argument and reference.group(0) in argument:
                continue
            found += [(number, reason) for reason in problems_in_reference(reference.group(0))]
    return found


def install_files(root):
    return sorted(p for p in root.rglob("*") if p.suffix in (".sh", ".yaml", ".yml") and "tests" not in p.relative_to(root).parts)


def main(arguments):
    paths = [pathlib.Path(a) for a in arguments] or install_files(pathlib.Path(__file__).resolve().parent.parent)
    failures = [f"{path}:{number}: {reason}" for path in paths for number, reason in check_text(path.read_text(encoding="utf-8"))]
    if failures:
        print("\n".join(failures), file=sys.stderr)
        return 1
    print(f"every image in {len(paths)} files is pinned by digest")
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
