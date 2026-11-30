"""EXC-910: every image the single-host install names is pinned by digest.

A tag moves: the same compose file would run different bytes on the next pull, and a registry
account that is taken over can push a hostile image under a tag it already holds. Run on the
files that name images:

    python3 pinned-images.py FILE...

The platform's own images (provisioning, studio, auth, graphql) are named by release version and
are built and published by this project's release; the release is where they are pinned, so they
are the one exception.
"""
import re
import sys

FIRST_PARTY = re.compile(r"^(?:docker\.io/)?excalibase/(?:provisioning|studio|excalibase-auth|excalibase-graphql)$")
REGISTRY = r"(?:docker\.io|ghcr\.io|quay\.io|gcr\.io|registry\.k8s\.io|mcr\.microsoft\.com)"
# A registry-qualified reference, or the value of an image: key; the optional tag and digest follow.
REFERENCE = re.compile(
    r"(?<![A-Za-z0-9./_-])(?P<name>" + REGISTRY + r"/[a-z0-9][a-z0-9._/-]*|(?<=image: )[a-z0-9][a-z0-9._/-]*)"
    r"(?P<tag>:[A-Za-z0-9_][A-Za-z0-9._-]*)?(?P<digest>@sha256:[0-9a-f]{64})?"
)


def unpinned(path):
    found = []
    with open(path, encoding="utf-8") as handle:
        for number, line in enumerate(handle, 1):
            code = line.split(" #", 1)[0] if not line.lstrip().startswith("#") else ""
            for match in REFERENCE.finditer(code):
                name = match.group("name")
                if FIRST_PARTY.match(name) or match.group("digest"):
                    continue
                # A name with only a ${VARIABLE} tag is read where the variable is set.
                found.append((number, match.group(0)))
    return found


if __name__ == "__main__":
    failures = [f"{path}:{number}: {ref} is not pinned by @sha256 digest" for path in sys.argv[1:] for number, ref in unpinned(path)]
    if failures:
        print("\n".join(failures), file=sys.stderr)
        sys.exit(1)
    print("every image is pinned by digest")
