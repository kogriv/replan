"""Lightweight tests for production Go selection and enforcement."""

import os
import unittest
from unittest.mock import patch

import release_go


class ReleaseGoTest(unittest.TestCase):
    def test_exact_local_go(self):
        with patch.dict(os.environ, {"GOTOOLCHAIN": "auto"}):
            with patch.object(release_go.subprocess, "check_output", return_value="go1.26.12\n") as probe:
                env = release_go.checked_go("1.26.12")
        self.assertEqual(env["GOTOOLCHAIN"], "local")
        probe.assert_called_once_with(("go", "env", "GOVERSION"), env=env, text=True)

    def test_wrong_go_versions_fail(self):
        for version in ("go1.24.1", "go1.26.13", "devel go1.26.12"):
            with self.subTest(version=version), patch.object(
                release_go.subprocess, "check_output", return_value=version
            ), self.assertRaisesRegex(ValueError, "require Go 1.26.12"):
                release_go.checked_go("1.26.12")

    def test_tag_pin_wins_over_current_and_legacy_settings(self):
        with patch.object(release_go, "git", side_effect=["commit", "commit", "pin entry", "1.26.12"]):
            self.assertEqual(release_go.tag_pin("v0.7.0"), "1.26.12")

    def test_missing_workflow_legacy_mapping_is_bound_to_commit(self):
        for tag in ("v0.1.0", "v0.2.0", "v0.6.0"):
            row = next(line.split() for line in release_go.LEGACY.read_text().splitlines() if line.startswith(tag + " "))
            with self.subTest(tag=tag), patch.object(release_go, "git", side_effect=[row[1], row[1], ""]):
                self.assertEqual(release_go.tag_pin(tag), "1.24.1")
        for tag in ("v0.2.0", "v9.9.9"):
            with self.subTest(tag=tag), patch.object(release_go, "git", side_effect=["other", "other", ""]):
                with self.assertRaisesRegex(ValueError, "no release Go pin or vetted legacy mapping"):
                    release_go.tag_pin(tag)

    def test_malformed_pin_and_mismatched_checkout_fail(self):
        with patch.object(release_go, "git", side_effect=["commit", "commit", "pin entry", "1.26"]):
            with self.assertRaisesRegex(ValueError, "exact Go patch"):
                release_go.tag_pin("v0.7.0")
        with patch.object(release_go, "git", side_effect=["tag-commit", "head-commit"]):
            with self.assertRaisesRegex(ValueError, "does not point to HEAD"):
                release_go.tag_pin("v0.7.0")
