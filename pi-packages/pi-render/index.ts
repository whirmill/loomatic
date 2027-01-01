/**
 * pi-render: compact, Claude Code style tool rows with Shiki syntax highlighting in the active Pi theme's
 * colours, a `❯ ` prompt in the input editor and a two-line footer. Rendering only: the package registers a
 * tool renderer resolver and a display-only Markdown transformer (agy's steps as cards, #704), and listens to four notification events (session_start, agent_start,
 * agent_settled, session_shutdown) that return nothing, to draw the editor and footer; it adds no tools,
 * prompt text, context hooks or tokens to what the model sees.
 */

import { CustomEditor } from "@earendil-works/pi-coding-agent";
import * as piTui from "@earendil-works/pi-tui";
import { createAgyStepTransformer, type MarkdownTransformer } from "./src/agy-steps.ts";
import { createFooter, createPromptEditor, wrapEditorWithPrompt, type FooterContext, type FooterProvider, type ChromeTheme } from "./src/chrome.ts";
import { Highlighter } from "./src/highlight.ts";
import { createRenderers } from "./src/renderers.ts";
import type { ThemeLike, TuiHelpers } from "./src/view.ts";

type Resolver = (toolName: string, next: () => { renderCall?: unknown; renderResult?: unknown } | undefined) => unknown;

/** The part of Pi's ExtensionContext (1.8.0) the editor and footer use. */
interface SessionContext extends FooterContext {
  mode?: string;
  hasUI: boolean;
  ui: {
    theme: ChromeTheme;
    getEditorComponent?(): unknown;
    setEditorComponent(factory: ((tui: unknown, theme: unknown, keybindings: unknown) => unknown) | undefined): void;
    setFooter(factory: ((tui: { requestRender(): void }, theme: ChromeTheme, footerData: FooterProvider) => unknown) | undefined): void;
  };
}

interface PiApi {
  registerToolRenderer(resolver: Resolver): void;
  registerMarkdownTransformer(transformer: MarkdownTransformer): void;
  on(event: "session_start" | "agent_start" | "agent_settled" | "session_shutdown", handler: (event: unknown, ctx: SessionContext) => void): void;
  getThinkingLevel(): string;
}

/** The only events pi-render listens to; each is a notification and its handler returns nothing. */
export const UI_EVENTS = ["session_start", "agent_start", "agent_settled", "session_shutdown"] as const;

export default function piRender(pi: PiApi): void {
  // Optional helpers are read off the namespace so an older pi-tui without colour mixing still loads.
  const helpers = piTui as unknown as Partial<TuiHelpers>;
  const tui: TuiHelpers = {
    visibleWidth: piTui.visibleWidth,
    truncateToWidth: piTui.truncateToWidth,
    mixColors: helpers.mixColors,
    backgroundAnsi: helpers.backgroundAnsi,
  };
  const renderers = createRenderers({ tui, highlighter: new Highlighter() });
  pi.registerToolRenderer((toolName, next) => renderers.resolve(toolName, next));

  // Agent state for the footer's `esc to interrupt`: agent_settled, not agent_end, is Pi's final-idle signal
  // (retries, compaction retries and queued messages run after agent_end).
  let working = false;
  let requestRender: (() => void) | undefined;
  // The prompt's colour is read from the live theme on every render, so `/theme` applies at once.
  let activeUi: SessionContext["ui"] | undefined;
  // Pi applies it to what it draws only: the message, the session file and the model keep the text.
  pi.registerMarkdownTransformer(createAgyStepTransformer({ draw: renderers.agyStep, theme: () => activeUi?.theme as ThemeLike | undefined,
    cwd: () => process.cwd() }), { messageTypes: ["assistant"] });
  const promptColour = () => (glyph: string) => activeUi?.theme.fg("accent", glyph) ?? glyph;
  const PromptEditor = createPromptEditor(CustomEditor, promptColour);

  pi.on("session_start", (_event, ctx) => {
    working = false;
    requestRender = undefined;
    // Component factories work only in the interactive TUI (RPC ignores them; print and JSON have no UI).
    if (!ctx.hasUI || (ctx.mode !== undefined && ctx.mode !== "tui")) return;
    activeUi = ctx.ui;
    // Pi resets extension UI on reload and session replacement; wrap an earlier extension's editor factory so
    // its input handling stays intact while still drawing the `❯ ` prompt.
    const existing = ctx.ui.getEditorComponent?.();
    ctx.ui.setEditorComponent(
      typeof existing === "function"
        ? wrapEditorWithPrompt(existing as (tui: unknown, theme: unknown, keybindings: unknown) => unknown, promptColour)
        : (tuiRef, theme, keybindings) => new PromptEditor(tuiRef, theme, keybindings, { embedWorkingStatus: true }),
    );
    ctx.ui.setFooter((tuiRef, theme, footerData) => {
      const render = () => tuiRef.requestRender();
      requestRender = render;
      return createFooter({
        ctx,
        theme,
        footerData,
        helpers: { visibleWidth: piTui.visibleWidth, truncateToWidth: piTui.truncateToWidth },
        requestRender: render,
        isWorking: () => working,
        thinkingLevel: () => pi.getThinkingLevel(),
        onDispose: () => {
          if (requestRender === render) requestRender = undefined;
        },
        home: process.env.HOME || process.env.USERPROFILE,
      });
    });
  });
  pi.on("agent_start", () => {
    working = true;
    requestRender?.();
  });
  pi.on("agent_settled", () => {
    working = false;
    requestRender?.();
  });
  pi.on("session_shutdown", () => {
    working = false;
    requestRender = undefined;
    activeUi = undefined;
  });
}
