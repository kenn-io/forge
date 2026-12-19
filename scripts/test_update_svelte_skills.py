import importlib.util
import json
import shutil
import sys
import tempfile
import unittest
from argparse import Namespace
from pathlib import Path
from unittest.mock import patch


SCRIPT_PATH = Path(__file__).with_name("update-svelte-skills.py")


def load_module():
    spec = importlib.util.spec_from_file_location("update_svelte_skills", SCRIPT_PATH)
    module = importlib.util.module_from_spec(spec)
    assert spec.loader is not None
    sys.modules[spec.name] = module
    spec.loader.exec_module(module)
    return module


class UpdateSvelteSkillsTest(unittest.TestCase):
    def test_default_ref_is_pinned_commit_sha(self):
        self.assertRegex(self.module.DEFAULT_REF, r"^[0-9a-f]{40}$")

    def setUp(self):
        self.module = load_module()
        self.temp_dir = tempfile.TemporaryDirectory()
        self.root = Path(self.temp_dir.name)
        (self.root / "skills").mkdir()
        (self.root / ".agents/skills").mkdir(parents=True)
        (self.root / ".claude/skills").mkdir(parents=True)

    def tearDown(self):
        self.temp_dir.cleanup()

    def write_skill(self, path: Path, name: str) -> None:
        path.mkdir(parents=True, exist_ok=True)
        (path / "SKILL.md").write_text(f"# {name}\n")

    def write_manifest(self, names: list[str]) -> None:
        (self.root / "skills/.svelte-managed.json").write_text(
            json.dumps({"skills": names}, indent=2) + "\n"
        )

    def test_download_failure_leaves_existing_skills_intact(self):
        self.write_skill(self.root / "skills/managed-old", "managed-old")
        self.write_skill(self.root / "skills/unrelated-local", "unrelated-local")
        self.write_manifest(["managed-old"])
        (self.root / ".agents/skills/managed-old").symlink_to(
            Path("../../skills/managed-old"), target_is_directory=True,
        )

        args = Namespace(ref="test-ref", target="all", dry_run=False)
        upstream = [
            self.module.RemoteEntry(
                entry_type="dir",
                path="tools/skills/managed-new",
                name="managed-new",
            ),
        ]

        with patch.object(self.module, "parse_args", return_value=args), patch.object(
            self.module, "repo_root", return_value=self.root,
        ), patch.object(
            self.module, "list_remote_directory", return_value=upstream,
        ), patch.object(
            self.module, "download_directory", side_effect=RuntimeError("boom"),
        ):
            with self.assertRaisesRegex(RuntimeError, "boom"):
                self.module.main()

        self.assertTrue((self.root / "skills/managed-old").is_dir())
        self.assertTrue((self.root / "skills/unrelated-local").is_dir())
        self.assertTrue((self.root / ".agents/skills/managed-old").is_symlink())

    def test_prunes_only_manifest_managed_skills(self):
        self.write_skill(self.root / "skills/managed-old", "managed-old")
        self.write_skill(self.root / "skills/unrelated-local", "unrelated-local")
        self.write_manifest(["managed-old"])
        (self.root / ".agents/skills/managed-old").symlink_to(
            Path("../../skills/managed-old"), target_is_directory=True,
        )

        args = Namespace(ref="test-ref", target="all", dry_run=False)
        upstream = [
            self.module.RemoteEntry(
                entry_type="dir",
                path="tools/skills/managed-new",
                name="managed-new",
            ),
        ]

        def fake_download_directory(_api_path: str, destination: Path, _ref: str) -> None:
            self.write_skill(destination, "managed-new")

        with patch.object(self.module, "parse_args", return_value=args), patch.object(
            self.module, "repo_root", return_value=self.root,
        ), patch.object(
            self.module, "list_remote_directory", return_value=upstream,
        ), patch.object(
            self.module, "download_directory", side_effect=fake_download_directory,
        ):
            result = self.module.main()

        self.assertEqual(result, 0)
        self.assertFalse((self.root / "skills/managed-old").exists())
        self.assertTrue((self.root / "skills/unrelated-local").is_dir())
        self.assertTrue((self.root / "skills/managed-new").is_dir())
        self.assertFalse((self.root / ".agents/skills/managed-old").exists())
        self.assertTrue((self.root / ".agents/skills/managed-new").is_symlink())

        manifest = json.loads((self.root / "skills/.svelte-managed.json").read_text())
        self.assertEqual(manifest, {"skills": ["managed-new"]})

    def test_normalizes_highlight_markers_from_markdown_examples(self):
        text = "```js\nconst { head, body } = +++await+++ render(App);\n```\n"

        self.assertEqual(
            self.module.normalize_markdown_code_examples(text),
            "```js\nconst { head, body } = await render(App);\n```\n",
        )

    def test_refreshes_reference_links_without_changing_code(self):
        skill = self.root / "skills/svelte-core-bestpractices"
        self.write_skill(skill, skill.name)
        refs = skill / "references"
        refs.mkdir()
        (refs / "snippet.md").write_text("## Snippet scope\n")
        page = refs / "svelte-reactivity.md"
        examples = (
            "`[inline](/docs/kit/example)` and [local](../SKILL.md)\n"
            "````md\n```\n[example](missing.md)\n```\n````\n"
            "~~~\n## MediaQuery\n[example]($effect)\n~~~\n"
        )
        page.write_text(
            "## createSubscriber\n"
            "[`MediaQuery`](\n    /docs/svelte/svelte-reactivity#MediaQuery)\n"
            "[spread](/tutorial/svelte/spread-props) [effect]($effect#$effect.pending)\n"
            "[snippet](snippet) [scope](/docs/svelte/snippet#Snippet-scope)\n"
            "[see [snippet]](/docs/svelte/snippet)\n"
            "[local](./snippet.md#Snippet-scope) [here](#createSubscriber)\n"
            "\n[kit]: /docs/kit/configuration\n\n"
            "[external](https://example.org/page#section)\n" + examples
        )
        expected = (
            "## createSubscriber\n"
            "[`MediaQuery`](\n    https://svelte.dev/docs/svelte/svelte-reactivity#MediaQuery)\n"
            "[spread](https://svelte.dev/tutorial/svelte/spread-props) "
            "[effect](https://svelte.dev/docs/svelte/$effect#$effect.pending)\n"
            "[snippet](snippet.md) [scope](snippet.md#Snippet-scope)\n"
            "[see [snippet]](snippet.md)\n"
            "[local](./snippet.md#Snippet-scope) [here](#createSubscriber)\n"
            "\n[kit]: https://svelte.dev/docs/kit/configuration\n\n"
            "[external](https://example.org/page#section)\n" + examples
        )
        for _ in range(2):
            self.module.apply_repo_skill_overrides(skill.name, skill)
            self.assertEqual(page.read_text(), expected)

    def test_preserves_quoted_fences_and_rewrites_quoted_prose(self):
        skill = self.root / "skills/svelte-core-bestpractices"
        page = skill / "references/snippet.md"
        page.parent.mkdir(parents=True)
        example = "> ```md\n> [literal](missing.md) [example](/docs/svelte/use)\n> ```\n"
        page.write_text(example + "> [actual](/docs/svelte/use)\n")
        self.module.apply_repo_skill_overrides(skill.name, skill)
        self.assertEqual(page.read_text(), example + "> [actual](https://svelte.dev/docs/svelte/use)\n")

    def test_rejects_missing_and_escaping_reference_destinations(self):
        skill = self.root / "skills/svelte-core-bestpractices"
        refs = skill / "references"
        refs.mkdir(parents=True)
        (refs / "snippet.md").write_text("## Snippet scope\n")
        outside = skill.parent / "outside.md"
        outside.touch()
        (refs / "escape").symlink_to(skill.parent, target_is_directory=True)
        for href in (
            "missing.md#anchor",
            "snippet.md#missing-section",
            "../../outside.md",
            "escape/outside.md",
        ):
            with self.subTest(href=href):
                (refs / "page.md").write_text(f"[broken]({href})\n")
                with self.assertRaisesRegex(RuntimeError, "page.md") as error:
                    self.module.apply_repo_skill_overrides(skill.name, skill)
                self.assertIn(href, str(error.exception))

    def test_copy_rejects_an_escaping_file_link_with_a_code_label(self):
        source = self.root / "skills/svelte-core-bestpractices"
        refs = source / "references"
        refs.mkdir(parents=True)
        outside = self.root / "outside.md"
        outside.touch()
        (refs / "alias.md").symlink_to(outside)
        (refs / "page.md").write_text("[`T[]`](alias.md)\n")
        with self.assertRaisesRegex(RuntimeError, "alias.md"):
            self.check_consumer_copy(source)

    def test_packaged_references_are_portable_in_a_clean_checkout(self):
        self.check_consumer_copy(SCRIPT_PATH.parent.parent / "skills/svelte-core-bestpractices")

    def check_consumer_copy(self, source: Path) -> None:
        skill = self.root / "consumer/svelte-core-bestpractices"
        shutil.copytree(source, skill, symlinks=True)
        refs = skill / "references"
        for page in refs.rglob("*.md"):
            if page.is_symlink():
                continue
            text = page.read_text()
            self.assertEqual(self.module.normalize_reference_links(text, page, skill), text, page.name)

    def test_applies_repo_svelte_code_writer_launcher(self):
        skill_dir = self.root / "skills/svelte-code-writer"
        skill_dir.mkdir(parents=True)
        (skill_dir / "SKILL.md").write_text(
            "\n".join(
                [
                    "You have access to `@sveltejs/mcp` CLI for Svelte-specific assistance. Use these commands via `npx`:",
                    "",
                    "```bash",
                    "npx @sveltejs/mcp list-sections",
                    "```",
                    "",
                    "```bash",
                    'npx @sveltejs/mcp get-documentation "$state,$derived,$effect"',
                    "```",
                    "",
                    "```bash",
                    "# Analyze inline code (escape $ as \\$)",
                    "npx @sveltejs/mcp svelte-autofixer '<script>let count = \\$state(0);</script>'",
                    "",
                    "# Analyze a file",
                    "npx @sveltejs/mcp svelte-autofixer ./src/lib/Component.svelte",
                    "```",
                    "",
                    "**Important:** When passing code with runes (`$state`, `$derived`, etc.) via the terminal, escape the `$` character as `\\$` to prevent shell variable substitution.",
                    "",
                    "1. **Uncertain about syntax?** Run `list-sections` then `get-documentation` for relevant topics",
                    "2. **Reviewing/debugging?** Run `svelte-autofixer` on the code to detect issues",
                    "3. **Always validate** - Run `svelte-autofixer` before finalizing any Svelte component",
                    "",
                ],
            ),
        )

        self.module.apply_repo_skill_overrides("svelte-code-writer", skill_dir)

        text = (skill_dir / "SKILL.md").read_text()
        self.assertIn("vp exec -- svelte-mcp <command>", text)
        self.assertIn("vp exec -- svelte-mcp list-sections", text)
        self.assertIn("vp exec -- svelte-mcp get-documentation '$state,$derived,$effect'", text)
        self.assertIn("Always include the `--` separator after `vp exec`", text)
        self.assertIn("'<script>let count = $state(0);</script>'", text)
        self.assertIn("./frontend/src/lib/Component.svelte", text)
        self.assertNotIn("npx @sveltejs/mcp", text)
        self.assertNotIn("bun x @sveltejs/mcp", text)


if __name__ == "__main__":
    unittest.main()
