# Design Guideline Prompts for `stash` (Encrypted Vault UI)

This document provides reusable Markdown design guideline prompts for LLMs generating, reviewing, or refactoring UI views for **stash** (`redmatter.fun`), incorporating both the **dark-mode AES-256 vault** redesigns (Card View, Table View, Expandable Rows, Vault Status & Security) and the **light-mode Card View** redesign.

The prompts describe the target design, not the current UI. The app already has card and table views, expandable table rows, dark and light mode, type and tag filters, sorting, and the vault status dialog. It does **not** have row checkboxes, a sync status, a rows-per-page selector or total count (pages hold 50 items), a storage progress ring, session locations, a cipher table, or secret rotation in the UI (that is the `stash rotate-secret` command). Do not add controls for these without the backend work.

**Encryption claims:** Stash encrypts on the server, which holds the master secret. Never describe it as client-side, end-to-end, or zero-knowledge.

---

## 1. Master System Prompt (All Views)

```markdown
You are a senior UI/UX engineer designing interfaces for **stash**, a self-hosted personal vault and developer artifact manager that encrypts everything at rest with AES-256-GCM on the server. Never call it client-side encrypted, end-to-end encrypted, or zero-knowledge.

### Core Aesthetic & Tokens
- **Themes**: Support both a **dark slate vault theme** (default for secrets/crypto views: deep navy-charcoal canvas, hairline slate borders, crisp cyan/indigo accents) and a **light-mode theme** (off-white canvas, subtle hairline borders, high-contrast ink for reading long notes and previews).
- **Brand & Security Anchor**: Always surface the `stash` wordmark, lock/shield emblem, and an `AES-256` / `AES-256-GCM` encryption indicator in the top navigation bar.
- **Typography**: Clean sans-serif UI copy with tabular numerals for counts, timestamps, and byte sizes; monospace for filenames, hashes, CLI snippets, and secrets.
- **Safety & Destructive Actions**: Never place delete/revoke actions next to primary read/copy/download buttons without visual separation (e.g., muted danger tint, spacing, or overflow menu). Mask secrets by default (`••••••••`).

### Global Header & Filter Strip
- **Top bar**: Brand + encryption badge on the left; global search (`Search title, filename, tags, or text...`), `+ New Item`, view switcher (Card / Table), sync status pill, theme toggle, settings, and `Logout` on the right.
- **Category & Tag Facets**: Keep category count pills (`All`, `Snippets`, `Notes`, `Secrets`, `Files`, `Images`, `Docs`, `Media`, `Archives`) and tag chips (`#confidential`, `#github`, `#key`) in a compact horizontal strip paired with a `Sort` dropdown (`Newest`, `Updated`, `Oldest`, `Largest`, `Title A-Z`) and result count readout.
```

---

## 2. Card View Prompt (Dark & Light Themes)

```markdown
Design the **stash** Card View as a responsive multi-column masonry/grid that prioritizes scannability and media integrity.

- **Card Header**: Type badge (`note`, `bundle`, `file`, `secret`, `snippet`, `archive`, `media`), optional star/pin indicator, file count/size metadata (e.g., `5 files · 43.9 MB`), and relative timestamp (`9h ago`, `edited`).
- **Content Previews**:
  - *Bundles & Galleries*: Uniform thumbnail aspect ratios with clean filenames/captions; avoid uneven cropping.
  - *Media*: Embedded player frame with duration/controls and quick download.
  - *Notes & Prompts*: Truncated high-contrast excerpt with an explicit `Show more` toggle.
  - *Archives*: Collapsible file-tree preview or `Browse archive` + `Download (.zip)`.
  - *Secrets*: Masked value (`••••••••`) with copy/reveal affordance.
- **Card Footer**: Single compact action row (copy, preview/zip/download, share, star) with destructive delete visually isolated.
- **Theme Adaptation**: In light mode, increase border contrast slightly and soften media frames so long-form notes remain effortless to read.
```

---

## 3. Table View & Expandable Rows Prompt

```markdown
Design the **stash** Table View for dense triage across dozens of encrypted items without clipping titles or tags.

- **Columns**: Checkbox, expand chevron (`>`), `NAME` (title + subtle filename/subtitle), `TYPE` (color-coded pill), `TAGS` (unclipped `#tag` badges or `—`), `DETAILS / SIZE` (standardized byte size + format/encryption note), `CREATED` (relative age), and `ACTIONS`.
- **Expandable Sub-Panels**: When a row expands (e.g., image bundles, long markdown prompts, or `.zip` trees), render a framed sub-panel inside the row with uniform thumbnails or scrollable file lists—never stretch adjacent columns.
- **Pagination & Density**: Anchor item counts (`Showing X–Y of N items`), page controls, and a `Rows per page` selector at the bottom.
```

---

## 4. Vault Status & Security View Prompt

```markdown
Design the **Vault Status & Security** view as an operational audit screen with clear hierarchy and zero ambiguity.

- **Top KPI Row**: Four balanced cards—`Storage & Disk Usage` (progress ring/bar + DB/blob counts), `Vault Inventory` (total + per-type pills), `Cryptographic Health` (`AES-256-GCM` at rest, with a note that item types, sizes, and timestamps are not encrypted), and `Security Sessions` (active count + share-link summary).
- **Backup Card**: Dedicated `Encrypted Backup (.zip)` block explaining atomic snapshot + master secret requirements, paired with a primary download action and a pointer to the `stash rotate-secret` command.
- **Sessions & Policy**: List active devices with IP, location/network tag, expiration, `Current` badge, per-row `Revoke`, a top-level `Revoke All Other Sessions` button, an explicit empty state for `Active Share Links (0)`, and a compact cipher/KDF audit table.
```

---

## 5. QA & Review Checklist Prompt (For LLM Self-Checks)

```markdown
Audit this UI implementation against **stash** guidelines and list any defects:
1. Are `AES-256` status, search, category counts, and view toggles visible above the fold?
2. Do bundle thumbnails and long notes avoid layout shift or clipped tag pills?
3. Are secrets masked by default and destructive actions (`Delete`, `Revoke`) separated from safe actions?
4. Do dark and light modes maintain readable contrast across borders, badges, and metadata?
```
