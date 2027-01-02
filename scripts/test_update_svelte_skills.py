import importlib.util
import json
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

    def test_missing_release_leaves_existing_skills_intact(self):
        self.write_skill(self.root / "skills/managed-old", "managed-old")
        self.write_skill(self.root / "skills/unrelated-local", "unrelated-local")
        self.write_manifest(["managed-old"])
        (self.root / ".agents/skills/managed-old").symlink_to(
            Path("../../skills/managed-old"), target_is_directory=True,
        )

        args = Namespace(skill=[["managed-new", str(self.root / "missing")]], target="all", dry_run=False)

        with patch.object(self.module, "parse_args", return_value=args), patch.object(
            self.module, "repo_root", return_value=self.root,
        ):
            with self.assertRaisesRegex(RuntimeError, "managed-new: missing SKILL.md"):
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

        released = self.root / "installs/managed-new/1.0.0"
        self.write_skill(released, "managed-new")
        args = Namespace(skill=[["managed-new", str(released)]], target="all", dry_run=False)

        with patch.object(self.module, "parse_args", return_value=args), patch.object(
            self.module, "repo_root", return_value=self.root,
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

    def test_rejects_skill_names_that_leave_the_skills_directory(self):
        victim = self.root / "frontend"
        self.write_skill(victim, "frontend")
        released = self.root / "released"
        self.write_skill(released, "released")
        bad_names = ("", ".", "..", "../frontend", "a/../../frontend", "..\\frontend", str(victim))
        for source in ("argument", "manifest"):
            for name in bad_names:
                with self.subTest(source=source, name=name):
                    skill = name if source == "argument" else "managed-new"
                    self.write_manifest([name] if source == "manifest" else [])
                    args = Namespace(skill=[[skill, str(released)]], target="all", dry_run=False)
                    with patch.object(self.module, "parse_args", return_value=args), patch.object(
                        self.module, "repo_root", return_value=self.root,
                    ), self.assertRaisesRegex(RuntimeError, "Invalid skill name"):
                        self.module.main()
                    self.assertEqual((victim / "SKILL.md").read_text(), "# frontend\n")
                    self.assertFalse((self.root / "skills/managed-new").exists())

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
        (refs / "demo(2).md").touch()
        page = refs / "svelte-reactivity.md"
        examples = (
            "`[inline](/docs/kit/example)` and [local](../SKILL.md)\n"
            "`multiline\n[example]($effect)`\n\n"
            "````md\n```\n[example](missing.md)\n```\n````\n"
            "~~~\n## MediaQuery\n[example]($effect)\n~~~\n"
            ">     [literal](missing.md)\n>\n"
            "> ```md\n> [example](/docs/svelte/use)\n> ```\n"
        )
        page.write_text(
            "## createSubscriber\n"
            "[`MediaQuery`](\n    /docs/svelte/svelte-reactivity#MediaQuery)\n"
            "Résumé [effect]($effect#$effect.pending) [demo](demo(2).md)\n"
            "[snippet](snippet) [scope](/docs/svelte/snippet#Snippet-scope)\n"
            "[see [snippet]](/docs/svelte/snippet)\n"
            "[local](./snippet.md#snippet-scope) [here](#createSubscriber)\n"
            "[external](https://example.org/page#section)\n\n"
            + examples
            + "> [actual](/docs/svelte/use) [spread][ref] [again][ref]\n>\n"
            "> [ref]: /tutorial/svelte/spread-props\n"
        )
        expected = (
            "## createSubscriber\n"
            "[`MediaQuery`](\n    https://svelte.dev/docs/svelte/svelte-reactivity#MediaQuery)\n"
            "Résumé [effect](https://svelte.dev/docs/svelte/$effect#$effect.pending) [demo](demo(2).md)\n"
            "[snippet](snippet.md) [scope](snippet.md#snippet-scope)\n"
            "[see [snippet]](snippet.md)\n"
            "[local](./snippet.md#snippet-scope) [here](#createsubscriber)\n"
            "[external](https://example.org/page#section)\n\n"
            + examples
            + "> [actual](https://svelte.dev/docs/svelte/use) [spread][ref] [again][ref]\n>\n"
            "> [ref]: https://svelte.dev/tutorial/svelte/spread-props\n"
        )
        for _ in range(2):
            self.module.apply_repo_skill_overrides(skill.name, skill)
            self.assertEqual(page.read_text(), expected)

    def test_rejects_missing_and_escaping_reference_destinations(self):
        skill = self.root / "skills/svelte-core-bestpractices"
        refs = skill / "references"
        refs.mkdir(parents=True)
        (refs / "snippet.md").write_text("## Snippet scope\n")
        outside = skill.parent / "outside.md"
        outside.touch()
        (refs / "escape").symlink_to(skill.parent, target_is_directory=True)
        (refs / "alias.md").symlink_to(outside)
        for href, markdown in (
            ("missing.md", "[broken](missing.md)"),
            ("snippet.md#missing-section", "[broken](snippet.md#missing-section)"),
            ("../../outside.md", "[broken](../../outside.md)"),
            ("escape/outside.md", "[broken](escape/outside.md)"),
            ("alias.md", "[`T[]`](alias.md)"),
            ("absent.md", "> [link][ref]\n>\n> [ref]: absent.md"),
        ):
            with self.subTest(href=href):
                (refs / "page.md").write_text(markdown + "\n")
                with self.assertRaisesRegex(RuntimeError, "page.md") as error:
                    self.module.apply_repo_skill_overrides(skill.name, skill)
                self.assertIn(href, str(error.exception))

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
