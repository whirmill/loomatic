---
name: frontend-design
description: Visually led frontend work (landing pages, websites, app surfaces, prototypes, game UI) and accessibility checks or fixes (WCAG, keyboard, focus, labels, contrast, screen readers).
---

<!-- Modified by the Loomatic project (https://github.com/whirmill/loomatic) from the upstream file (Apache-2.0 section 4(b)); see NOTICE and THIRD_PARTY_NOTICES.md. -->

# Frontend design and accessibility

Start from the brief and the existing product: design system, content, components,
assets and interaction conventions. Preserve them unless a redesign is requested.
Routine frontend bug fixes do not need this skill's design guidance.

## Design

Choose a coherent visual direction when the task calls for one. Use hierarchy,
spacing, typography, contrast and content structure for the user's purpose; pick
layouts from the content (tables for comparison, lists for repeated items, cards
when grouping helps, imagery only when it adds meaning). Heroes, full-bleed
layouts and motion are choices, not requirements; impose no counts of sections,
fonts or effects. Marketing work makes the offer and next action clear;
operational apps prioritize orientation, state and useful actions. Keep design
commentary out of the product. Motion only for feedback, navigation or requested
atmosphere, respecting `prefers-reduced-motion`.

## Accessibility

- Prefer native controls, labels, links and `<dialog>` over custom ARIA; native
  buttons already handle Enter/Space. Custom widgets need the complete keyboard,
  focus, state and naming contract.
- Dialogs: `showModal()`, named by the visible heading (`aria-labelledby`), a
  close action; verify initial focus, Escape, containment and return focus.
- Errors: associate messages with inputs; avoid duplicate live-region announcements.
- Contrast (WCAG 2.2 AA): 4.5:1 for normal text, 3:1 for large text (at least
  18pt/24 CSS px, or 14pt/~18.67 CSS px bold); non-text contrast and focus
  visibility are separate criteria.
- Drag interactions need a single-pointer alternative, not only a keyboard path.

Read [WCAG index](references/WCAG.md) only for the criterion relevant to the change.
Automated scans cannot prove keyboard or screen-reader behavior; state what was not
tested and do not install global packages just to audit.

## Verification

Check responsive layout, legibility, keyboard/focus behavior, loading/error states
and the requested interaction in proportion to the change; use browser-debug when
browser evidence resolves a visual or runtime question. Report what was observed.
