# WCAG 2.2 task index

This is a non-exhaustive navigation aid, not a conformance checklist. Use the
[W3C Quick Reference](https://www.w3.org/WAI/WCAG22/quickref/) to filter the full
set by level and technology. The [Recommendation](https://www.w3.org/TR/WCAG22/)
is normative; Understanding pages and APG patterns explain implementation.
Read the criteria relevant to the requested change, including their exceptions.

| Task | Primary reference |
|------|-------------------|
| Text alternatives, including decorative content | [1.1.1 Non-text Content](https://www.w3.org/WAI/WCAG22/Understanding/non-text-content.html) |
| Prerecorded synchronized media | [1.2.3 Audio Description or Media Alternative](https://www.w3.org/WAI/WCAG22/Understanding/audio-description-or-media-alternative-prerecorded.html) |
| Labels and relationships | [1.3.1 Info and Relationships](https://www.w3.org/WAI/WCAG22/Understanding/info-and-relationships.html), [4.1.2 Name, Role, Value](https://www.w3.org/WAI/WCAG22/Understanding/name-role-value.html) |
| Keyboard operation and traps | [2.1.1 Keyboard](https://www.w3.org/WAI/WCAG22/Understanding/keyboard.html), [2.1.2 No Keyboard Trap](https://www.w3.org/WAI/WCAG22/Understanding/no-keyboard-trap.html) |
| Focus visibility versus occlusion | [2.4.7 Focus Visible](https://www.w3.org/WAI/WCAG22/Understanding/focus-visible.html), [2.4.11 Focus Not Obscured](https://www.w3.org/WAI/WCAG22/Understanding/focus-not-obscured-minimum.html), [2.4.13 Focus Appearance](https://www.w3.org/WAI/WCAG22/Understanding/focus-appearance.html) |
| Text and component contrast | [1.4.3 Contrast](https://www.w3.org/WAI/WCAG22/Understanding/contrast-minimum.html), [1.4.11 Non-text Contrast](https://www.w3.org/WAI/WCAG22/Understanding/non-text-contrast.html) |
| Zoom and reflow | [1.4.4 Resize Text](https://www.w3.org/WAI/WCAG22/Understanding/resize-text.html), [1.4.10 Reflow](https://www.w3.org/WAI/WCAG22/Understanding/reflow.html) |
| Pointer activation and target size | [2.5.2 Pointer Cancellation](https://www.w3.org/WAI/WCAG22/Understanding/pointer-cancellation.html), [2.5.8 Target Size](https://www.w3.org/WAI/WCAG22/Understanding/target-size-minimum.html) |
| Input errors and status announcements | [3.3.1 Error Identification](https://www.w3.org/WAI/WCAG22/Understanding/error-identification.html), [4.1.3 Status Messages](https://www.w3.org/WAI/WCAG22/Understanding/status-messages.html) |
| Dialog naming, initial focus and return focus | [WAI-ARIA modal dialog pattern](https://www.w3.org/WAI/ARIA/apg/patterns/dialog-modal/) |

Avoid treating compressed summaries as the criterion itself. Decorative content
can be hidden from assistive technology; not every image needs an announced name.
Reflow has orientation-specific dimensions and exceptions for necessary
2D layouts. Pointer Cancellation has several permitted mechanisms. Focus
Appearance and Focus Not Obscured address different requirements.

Sources checked 2026-10-10. Automated checks cover only part of conformance;
report the actual interaction and assistive-technology checks performed.
