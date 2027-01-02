#!/usr/bin/env python3

from __future__ import annotations

import argparse
import json
import os
import re
import shutil
import subprocess
import sys
import tempfile
import urllib.parse
from pathlib import Path


MANIFEST_NAME = ".svelte-managed.json"

TARGETS = {
    "codex": Path(".agents/skills"),
    "claude": Path(".claude/skills"),
}


def parse_args() -> argparse.Namespace:
    parser = argparse.ArgumentParser(
        description=(
            "Sync Svelte AI skills from sveltejs/ai-tools into repo-local skills/"
            " and manage per-skill symlinks for Codex and Claude."
        ),
        epilog=(
            "Notes:\n"
            "- Run `make svelte-skills`. It passes the releases that mise.lock pins.\n"
            "- Run with Python 3.10+ and the Go toolchain specified in go.mod.\n"
            "- Reference links are parsed with the repo-pinned Goldmark via go run ./tools/svelterefs.\n"
            "- skills/ is checked-in source of truth.\n"
            "- .agents/skills/ and .claude/skills/ entries are managed as symlinks.\n"
            "- Existing non-symlink paths at target locations are preserved as local overrides.\n"
            "- If an older clone still has generated directories where tracked symlinks should land, remove those directories once and rerun this command."
        ),
        formatter_class=argparse.RawDescriptionHelpFormatter,
    )
    parser.add_argument(
        "--skill",
        action="append",
        nargs=2,
        required=True,
        metavar=("NAME", "DIR"),
        help=(
            "A skill and the directory that holds its released files. Repeat for each skill."
            " Skills that an earlier run installed and this list leaves out are removed."
        ),
    )
    parser.add_argument(
        "--target",
        choices=("all", "codex", "claude"),
        default="all",
        help="Which agent skill targets to update.",
    )
    parser.add_argument(
        "--dry-run",
        action="store_true",
        help="Print planned changes without writing files.",
    )
    return parser.parse_args()


def repo_root() -> Path:
    return Path(__file__).resolve().parent.parent


def check_skill_name(name: str) -> None:
    # The name becomes a directory that this script replaces or deletes.
    if re.fullmatch(r"[A-Za-z0-9][A-Za-z0-9._-]*", name) is None:
        raise RuntimeError(f"Invalid skill name: {name!r}")


def selected_targets(target_arg: str) -> dict[str, Path]:
    if target_arg == "all":
        return TARGETS.copy()
    return {target_arg: TARGETS[target_arg]}


def normalize_markdown_code_examples(text: str) -> str:
    return text.replace("+++", "")


def portable_reference_link(
    href: str, page: Path, skill_dir: Path, headings: dict[Path, set[str]],
) -> str:
    url = urllib.parse.urlsplit(href)
    if (url.scheme in ("http", "https") and url.netloc) or url.scheme == "mailto":
        return href

    path = urllib.parse.unquote(url.path)
    if url.scheme or url.netloc or (path.startswith("/") and ".." in Path(path).parts):
        raise RuntimeError(f"{page}: invalid reference link {href}")

    # Preserve explicit files. Only short names like @render and $effect
    # can be Svelte docs routes when the relative file doesn't exist.
    fragment = urllib.parse.unquote(url.fragment).lower()
    slug = path.removeprefix("/docs/svelte/")
    is_slug = re.fullmatch(r"[$@\w-]+", slug) is not None
    if path and not path.startswith("/"):
        target = (page.parent / path).resolve()
        if not target.is_relative_to(skill_dir):
            raise RuntimeError(f"{page}: reference escapes the skill: {href}")
        if target.is_file():
            if fragment and fragment not in headings.get(target, ()):
                raise RuntimeError(f"{page}: missing section: {href}")
            return url._replace(fragment=fragment).geturl()
        if not is_slug:
            raise RuntimeError(f"{page}: missing reference: {href}")

    # Bundled pages can be excerpts. Keep a section link local only if
    # the heading is present, otherwise use the full page on svelte.dev.
    if not path or is_slug:
        target = page.with_name(f"{slug}.md") if path else page
        sections = headings.get(target)
        if sections is not None and (not fragment or fragment in sections):
            return url._replace(path=target.name if path else "", fragment=fragment).geturl()

    return urllib.parse.urljoin(f"https://svelte.dev/docs/svelte/{page.stem}", href)


def normalize_reference_links(pages: dict[Path, str], skill_dir: Path) -> None:
    # Parse the whole bundle once, including headings in partial pages.
    result = subprocess.run(
        ["go", "run", "./tools/svelterefs"],
        cwd=repo_root(),
        input=json.dumps({str(path): text for path, text in pages.items()}),
        stdout=subprocess.PIPE,
        text=True,
        check=True,
    )
    parsed = json.loads(result.stdout)
    # Match the heading IDs emitted by the Docs renderer (markdown.ts::slugify).
    headings = {
        Path(path): {re.sub(r"[^a-z0-9]+", "-", h.lower()).strip("-") for h in info["headings"]}
        for path, info in parsed.items()
    }
    for path, text in pages.items():
        if not path.is_relative_to(skill_dir / "references"):
            continue
        # Goldmark offsets are UTF-8 byte positions. Work backwards so a
        # replacement cannot move any of the remaining destinations.
        data = bytearray(text, "utf-8")
        for start, end in sorted(parsed[str(path)]["links"], reverse=True):
            href = data[start:end].decode()
            data[start:end] = portable_reference_link(href, path, skill_dir, headings).encode()
        pages[path] = data.decode()


def apply_repo_skill_overrides(skill_name: str, source_dir: Path) -> None:
    source_dir = source_dir.resolve()
    pages = {
        path: normalize_markdown_code_examples(path.read_text())
        for path in source_dir.rglob("*.md") if not path.is_symlink()
    }
    if skill_name == "svelte-core-bestpractices":
        normalize_reference_links(pages, source_dir)
    for path, text in pages.items():
        path.write_text(text)

    if skill_name != "svelte-code-writer":
        return

    skill_path = source_dir / "SKILL.md"
    text = skill_path.read_text()
    text = text.replace(
        "You have access to `@sveltejs/mcp` CLI for Svelte-specific assistance. Use these commands via `npx`:",
        "Use the repo-installed `@sveltejs/mcp` CLI for Svelte-specific assistance:\n\n"
        "```bash\n"
        "vp exec -- svelte-mcp <command>\n"
        "```\n\n"
        "Run these commands from the repository root. Always include the `--` separator after `vp exec`; without it, Vite+ exits before running `svelte-mcp`. Do not use `npx`, `npm`, or `bun x` for this tool.",
    )
    text = text.replace("npx @sveltejs/mcp ", "vp exec -- svelte-mcp ")
    text = text.replace(
        'vp exec -- svelte-mcp get-documentation "$state,$derived,$effect"',
        "vp exec -- svelte-mcp get-documentation '$state,$derived,$effect'",
    )
    text = text.replace(
        "# Analyze inline code (escape $ as \\$)\n"
        "vp exec -- svelte-mcp svelte-autofixer '<script>let count = \\$state(0);</script>'",
        "# Analyze inline code\n"
        "vp exec -- svelte-mcp svelte-autofixer '<script>let count = $state(0);</script>'",
    )
    text = text.replace(
        "vp exec -- svelte-mcp svelte-autofixer ./src/lib/Component.svelte",
        "vp exec -- svelte-mcp svelte-autofixer ./frontend/src/lib/Component.svelte",
    )
    text = text.replace(
        "**Important:** When passing code with runes (`$state`, `$derived`, etc.) via the terminal, escape the `$` character as `\\$` to prevent shell variable substitution.",
        "**Important:** When passing code with runes (`$state`, `$derived`, etc.) via the terminal, wrap inline code in single quotes. If you use double quotes, escape `$` as `\\$` to prevent shell variable substitution.",
    )
    text = text.replace(
        "1. **Uncertain about syntax?** Run `list-sections` then `get-documentation` for relevant topics\n"
        "2. **Reviewing/debugging?** Run `svelte-autofixer` on the code to detect issues",
        "1. **Uncertain about syntax?** Run `list-sections` then `get-documentation` for relevant topics with `vp exec -- svelte-mcp`\n"
        "2. **Reviewing/debugging?** Run `svelte-autofixer` on the code with `vp exec -- svelte-mcp` to detect issues",
    )
    skill_path.write_text(text)


def install_directory(source_dir: Path, target_dir: Path, dry_run: bool) -> None:
    action = "replace" if target_dir.exists() or target_dir.is_symlink() else "create"
    print(f"{action}: {target_dir}")

    if dry_run:
        return

    target_dir.parent.mkdir(parents=True, exist_ok=True)
    backup_dir = target_dir.parent / f".{target_dir.name}.bak"

    if backup_dir.exists():
        if backup_dir.is_symlink():
            backup_dir.unlink()
        else:
            shutil.rmtree(backup_dir)

    with tempfile.TemporaryDirectory(dir=str(target_dir.parent), prefix=f".{target_dir.name}.tmp-") as tmp:
        staged_dir = Path(tmp) / target_dir.name
        shutil.copytree(source_dir, staged_dir)

        try:
            if target_dir.exists() or target_dir.is_symlink():
                target_dir.rename(backup_dir)

            staged_dir.rename(target_dir)

            if backup_dir.exists():
                if backup_dir.is_symlink():
                    backup_dir.unlink()
                else:
                    shutil.rmtree(backup_dir)
        except Exception:
            if backup_dir.exists() and not target_dir.exists() and not target_dir.is_symlink():
                backup_dir.rename(target_dir)
            raise


def manifest_path(shared_root: Path) -> Path:
    return shared_root / MANIFEST_NAME


def read_managed_skills(shared_root: Path) -> set[str]:
    path = manifest_path(shared_root)
    if not path.is_file():
        return set()

    payload = json.loads(path.read_text())
    if not isinstance(payload, dict):
        raise RuntimeError(f"Malformed managed skills manifest: {path}")

    skills = payload.get("skills")
    if not isinstance(skills, list) or not all(isinstance(skill, str) for skill in skills):
        raise RuntimeError(f"Malformed managed skills manifest: {path}")
    for skill in skills:
        check_skill_name(skill)

    return set(skills)


def write_managed_skills(shared_root: Path, skill_names: set[str], dry_run: bool) -> None:
    path = manifest_path(shared_root)
    print(f"write manifest: {path}")
    if dry_run:
        return

    shared_root.mkdir(parents=True, exist_ok=True)
    payload = json.dumps({"skills": sorted(skill_names)}, indent=2) + "\n"
    with tempfile.NamedTemporaryFile(
        dir=str(shared_root),
        prefix=f".{MANIFEST_NAME}.",
        delete=False,
        mode="w",
        encoding="utf-8",
    ) as temp_file:
        temp_file.write(payload)
        temp_path = Path(temp_file.name)

    temp_path.replace(path)


def prune_shared_skills(shared_root: Path, previous_managed: set[str], current_managed: set[str], dry_run: bool) -> None:
    for skill_name in sorted(previous_managed - current_managed):
        entry = shared_root / skill_name
        if not entry.exists() and not entry.is_symlink():
            continue

        print(f"prune shared: {entry}")
        if dry_run:
            continue

        if entry.is_symlink() or entry.is_file():
            entry.unlink()
        else:
            shutil.rmtree(entry)


def prune_target_links(target_root: Path, shared_root: Path, previous_managed: set[str], current_managed: set[str], dry_run: bool) -> None:
    if not target_root.exists():
        return

    for skill_name in sorted(previous_managed - current_managed):
        entry = target_root / skill_name
        if not entry.is_symlink():
            continue

        resolved = (entry.parent / entry.readlink()).resolve()
        expected_target = (shared_root / skill_name).resolve()
        if resolved != expected_target:
            continue

        print(f"prune link: {entry}")
        if not dry_run:
            entry.unlink()


def ensure_symlink(link_path: Path, target_path: Path, dry_run: bool) -> None:
    link_parent = link_path.parent
    relative_target = Path(
        os.path.relpath(target_path.resolve(), start=link_parent.resolve())
    )

    if link_path.is_symlink():
        current_target = Path(link_path.readlink())
        if current_target == relative_target:
            print(f"ok: {link_path} -> {relative_target}")
            return

        print(f"relink: {link_path} -> {relative_target}")
        if not dry_run:
            link_path.unlink()
            link_path.symlink_to(relative_target, target_is_directory=True)
        return

    if link_path.exists():
        print(f"preserve override: {link_path}")
        return

    print(f"link: {link_path} -> {relative_target}")
    if dry_run:
        return

    link_parent.mkdir(parents=True, exist_ok=True)
    link_path.symlink_to(relative_target, target_is_directory=True)


def main() -> int:
    args = parse_args()
    root = repo_root()
    targets = selected_targets(args.target)
    shared_root = root / "skills"

    print(f"repo: {root}")
    print("targets:")
    for name, rel_path in targets.items():
        print(f"  - {name}: {root / rel_path}")
    if args.dry_run:
        print("mode: dry-run")

    released = {name: Path(directory) for name, directory in sorted(args.skill)}
    skill_names = list(released)
    for skill_name in skill_names:
        check_skill_name(skill_name)
    print("skills:")
    for skill_name in skill_names:
        print(f"  - {skill_name}")

    with tempfile.TemporaryDirectory(prefix="svelte-skills-") as temp_dir:
        workspace = Path(temp_dir)
        extracted: dict[str, Path] = {}
        skill_name_set = set(skill_names)
        previous_managed = read_managed_skills(shared_root)

        for skill_name, released_dir in released.items():
            if not (released_dir / "SKILL.md").is_file():
                raise RuntimeError(f"{skill_name}: missing SKILL.md in {released_dir}")

            local_dir = workspace / skill_name
            shutil.copytree(released_dir, local_dir)
            apply_repo_skill_overrides(skill_name, local_dir)
            extracted[skill_name] = local_dir

        for skill_name, source_dir in extracted.items():
            install_directory(source_dir, shared_root / skill_name, args.dry_run)

        for target_name, target_rel_path in targets.items():
            print(f"link target: {target_name}")
            target_root = root / target_rel_path
            for skill_name in skill_names:
                ensure_symlink(
                    target_root / skill_name,
                    shared_root / skill_name,
                    args.dry_run,
                )

            prune_target_links(
                target_root,
                shared_root,
                previous_managed,
                skill_name_set,
                args.dry_run,
            )

        prune_shared_skills(shared_root, previous_managed, skill_name_set, args.dry_run)
        write_managed_skills(shared_root, skill_name_set, args.dry_run)

    print("done")
    return 0


if __name__ == "__main__":
    try:
        raise SystemExit(main())
    except Exception as exc:
        print(f"error: {exc}", file=sys.stderr)
        raise SystemExit(1)
