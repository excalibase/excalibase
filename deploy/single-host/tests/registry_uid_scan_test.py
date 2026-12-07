"""The uid scan of app_registry_check.py: every uid a Dockerfile can run as, and the users it cannot resolve."""
import unittest

from registry_uid_scan import image_uids, scan


class ScanTest(unittest.TestCase):
    def test_every_match_counts_not_only_the_last(self):
        uids, unresolved = scan("RUN adduser -S -u 65533 zot\nUSER 1000\n")
        self.assertEqual({"65533", "1000"}, uids)
        self.assertEqual([], unresolved)

    def test_user_instruction_in_any_case(self):
        self.assertEqual({"65533"}, scan("user 65533\n")[0])
        self.assertEqual({"65533"}, scan("User 65533:65533\n")[0])

    def test_short_uid_flag_without_a_space(self):
        self.assertEqual({"65533"}, scan("RUN adduser -u65533 zot\n")[0])

    def test_uid_flag_spellings(self):
        self.assertEqual({"65533"}, scan("RUN useradd --uid 65533 zot\n")[0])
        self.assertEqual({"65533"}, scan("RUN useradd --uid=65533 zot\n")[0])
        self.assertEqual({"65533"}, scan("RUN useradd -u 65533 zot\n")[0])

    def test_named_user_without_a_uid_is_unresolved(self):
        self.assertEqual(["zot"], scan("USER zot\n")[1])

    def test_named_user_made_by_adduser_is_resolved(self):
        uids, unresolved = scan("RUN adduser -D -u 1000 appuser\nUSER appuser\n")
        self.assertEqual({"1000"}, uids)
        self.assertEqual([], unresolved)

    def test_named_user_made_by_useradd_with_flags_after_the_name_is_resolved(self):
        self.assertEqual([], scan("RUN useradd appuser --uid 1000\nUSER appuser:appgroup\n")[1])

    def test_a_uid_made_for_another_name_does_not_resolve_the_user(self):
        self.assertEqual(["zot"], scan("RUN adduser -D -u 1000 appuser\nUSER zot\n")[1])

    def test_root_and_a_variable_user(self):
        self.assertEqual({"0"}, scan("USER root\n")[0])
        self.assertEqual(["$APP"], scan("USER $APP\n")[1])


if __name__ == "__main__":
    unittest.main()


class ImageUidsTest(unittest.TestCase):
    def test_a_named_user_nobody_looked_at_fails(self):
        uids, failure = image_uids("a/Dockerfile", "FROM base\nUSER someone\n", {})
        self.assertEqual(set(), uids)
        self.assertIn("a/Dockerfile runs as ['someone']", failure)

    def test_a_base_image_user_resolves_from_the_named_list(self):
        uids, failure = image_uids("a/Dockerfile", "FROM base\nUSER deno\n", {("a/Dockerfile", "deno"): "1000"})
        self.assertEqual({"1000"}, uids)
        self.assertIsNone(failure)

    def test_the_named_list_is_per_dockerfile(self):
        _, failure = image_uids("b/Dockerfile", "USER deno\n", {("a/Dockerfile", "deno"): "1000"})
        self.assertIsNotNone(failure)
