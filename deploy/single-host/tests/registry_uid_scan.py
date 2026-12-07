"""Every uid a Dockerfile can run as, for app_registry_check.py."""
import re

UID_FLAG = re.compile(r"(?:^|\s)(?:-u ?|--uid[ =])(\d+)", re.I)
USER_LINE = re.compile(r"^\s*USER\s+(\S+)", re.I | re.M)
ACCOUNT_LINE = re.compile(r"\b(?:adduser|useradd)\b", re.I)


def scan(text):
    """Returns (the uids the file runs as or makes, the named users with no uid found in the file)."""
    text = re.sub(r"\\\n", " ", text)
    uids = {uid for line in text.splitlines() for uid in UID_FLAG.findall(line)}
    unresolved = []
    for user in (match.split(":")[0] for match in USER_LINE.findall(text)):
        if user.isdigit():
            uids.add(user)
        elif user.lower() == "root":
            uids.add("0")
        elif not made_with_a_uid(text, user):
            unresolved.append(user)
    return uids, unresolved


def made_with_a_uid(text, user):
    name = re.compile(r"(?<![\w$-])" + re.escape(user) + r"(?![\w-])")
    return any(ACCOUNT_LINE.search(line) and UID_FLAG.search(line) and name.search(line) for line in text.splitlines())


def image_uids(name, text, base_users):
    """Returns (the uids the Dockerfile runs as, a failure naming the users no uid was found for, or None).
    base_users maps (Dockerfile, user) to the uid its base image gives that user."""
    uids, unresolved = scan(text)
    uids |= {base_users[name, user] for user in unresolved if (name, user) in base_users}
    unresolved = [user for user in unresolved if (name, user) not in base_users]
    if not unresolved:
        return uids, None
    return uids, f"{name} runs as {unresolved}, with no uid found for it"
