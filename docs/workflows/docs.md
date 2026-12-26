---
type: Guide
title: "Read and edit local Docs"
description: "Kenn Forge's Docs mode turns registered Markdown folders into a local reading and editing workspace."
generated: { by: claude-code/claude-opus-5-6, at: "2026-12-23T20:59:49Z" }
---

# Read and edit local Docs

Kenn Forge's **Docs** mode turns registered Markdown folders into a local
reading and editing workspace. Your files stay in those folders, and Forge does
not copy them into its database.

<figure class="workflow-shot">
  <img class="workflow-shot__image workflow-shot__image--light" src="../assets/generated/docs-workspace-light.svg" alt="Forge Docs workspace with a Markdown file, folder tree, and document outline in light mode">
  <img class="workflow-shot__image workflow-shot__image--dark" src="../assets/generated/docs-workspace-dark.svg" alt="Forge Docs workspace with a Markdown file, folder tree, and document outline in dark mode">
  <figcaption>Docs keeps the folder tree, rendered Markdown, and document outline together.</figcaption>
</figure>

## Register a folder

Enable Docs mode in your config and register a folder:

```toml
[modes]
docs = true
```

```sh
kenn-forge docs add-folder --name Notes ~/notes
```

You can also add a folder from the **Docs** page with **Add folder**, using the
folder browser or typing a path directly.

Once you register more than one folder, the folder switcher appears. Each
folder opens its `README.md` or `index.md` when one exists.

When Docs is narrower than 640 px, it opens to the file list instead. An open
document fills the width, and **Files** returns to the list.

## Find and read a document

Use the tree filter to narrow files by name. Docs reads Markdown files and
supported local images while ignoring content outside the registered folder.
Links between Markdown files and wiki-style links open inside Docs. An image
embed such as `![[chart.png]]` shows the image next to the note, or else one
with that name elsewhere in the folder.

Docs hides files that a `.gitignore` in the registered folder or its subfolders
ignores. As in Git, a `.gitignore` that is a link is not read. Unlike Git, Docs
also hides matching files that Git already tracks, and always treats upper and
lower case as different. `.gitignore` files above the folder,
`.git/info/exclude`, and global Git excludes do not count. To hide more, add a
`.kenn-forgeignore` file at the top of the folder. A `.gitignore` exception
cannot bring back what that file hides.

The outline follows headings in the selected document. A link with a heading
fragment opens the document at that section, so copied Docs URLs can point to a
specific passage.

To search filenames and document content across every registered folder, open
the command palette and type a query. Selecting a result opens that document in
Docs. When you already know part of a filename in the current folder, the
filter above the file tree is quicker.

## Edit files

Select **Edit** to change the current Markdown file, or use the file controls
to create, rename, and delete Markdown files. Saving writes the file back to
disk.

Unsaved text stays in the editor while you use another mode. Reloading or
closing the browser tab discards it after a warning.

Docs never overwrites an existing destination during create or rename. If a
file changed or disappeared on disk after you opened it, **Save** writes nothing
and keeps your text in the editor. Copy your text, then select **Cancel**. If
the current file loads, select **Edit** and combine the two. If the file is
gone, create a new file and paste your text into it.

A change that another program or a Git pull makes in the instant between
**Save**'s check and its write can still be lost.

## Pull and publish Git changes

Git-backed folders show **Pull** and **Publish** controls. **Pull** accepts
only a fast-forward update and refuses to overwrite tracked changes. Ignored,
untracked files follow Git's usual pull behavior, meaning Git may replace one
if the incoming commit starts tracking the same path.

**Publish** first shows your Markdown changes and any earlier commits you have
not pushed. It then commits the changes and pushes everything on the list. If
the branch gains another commit in the meantime, **Publish** stops, so you can
review the new list before you publish again. The list compares your branch with
its upstream as of your last fetch, pull, or push.

**Publish** stages Markdown changes only and includes Markdown files that are
already fully staged. Staged non-Markdown files, partially staged Markdown
files, conflicts, or a branch without an upstream block publication until you
resolve them with Git.

If a push fails after the commit succeeds, the local commit stays in the
folder. Fix the remote or upstream problem, then run `git push` in that folder.
**Publish** cannot retry because it has already committed the Markdown changes.

## Open Kata references

When a folder's task references belong to a Kata daemon, bind the folder to
that daemon:

```sh
kenn-forge docs add-folder --id project --daemon kata-main ~/project-docs
```

Recognized references can open the task in Kata. Docs does not show inline Kata
task detail, and Kata remains responsible for edits to the task.

Docs is currently a desktop-first view and has no dedicated `/m` route.
