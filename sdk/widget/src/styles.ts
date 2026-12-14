// The widget's styles: light DOM, `pl-` classes, all inside the CSS layer `parley`.
// Every declaration except custom properties gets !important. Inside a layer, !important outranks the host's
// unlayered rules (a global `button { color: red }`, a CSS reset), so the widget keeps its look. The host themes
// the widget through the --pl-* variables, which stay normal declarations. Keyframes stay in `tokens`: a keyframe
// ignores declarations with !important.

const tokens = `
:where(parley-inbox, parley-channel, parley-launcher) {
  --pl-font: system-ui, -apple-system, "Segoe UI", Roboto, sans-serif;
  --pl-canvas: #F3F4F6; --pl-surface: #FFFFFF; --pl-sunk: #F7F8F9; --pl-ink: #1C2026; --pl-muted: #5F6873; --pl-faint: #8A929C;
  --pl-line: #E2E5E9; --pl-accent: #2F5D8A; --pl-accent-ink: #FFFFFF; --pl-accent-soft: #E7EEF6;
  --pl-alias: #5B4E8C; --pl-alias-soft: #EEEBF7; --pl-hidden: #6E737A; --pl-restricted: #8A5A12; --pl-restricted-soft: #FBF3E4;
  --pl-bad: #B42318; --pl-bad-soft: #FDECEA; --pl-ok: #1E6B45;
  --pl-radius: 8px; --pl-row: 44px; --pl-space: 8px; --pl-size: 14px;
  display: block;
}
:where(parley-inbox, parley-channel) { height: 100%; min-height: 320px; }
.pl-root[data-mode=dark] {
  --pl-canvas: #15181C; --pl-surface: #1D2126; --pl-sunk: #181B1F; --pl-ink: #E7EAEE; --pl-muted: #A3ABB5; --pl-faint: #7D8590;
  --pl-line: #2D3339; --pl-accent: #7FA7D1; --pl-accent-ink: #0F1A26; --pl-accent-soft: #22303F;
  --pl-alias: #B7A9EC; --pl-alias-soft: #2B2740; --pl-hidden: #9BA1A8; --pl-restricted: #E0B15E; --pl-restricted-soft: #2E2618;
  --pl-bad: #F97066; --pl-bad-soft: #3A1E1C; --pl-ok: #6FCF97;
}
@media (prefers-color-scheme: dark) {
  .pl-root[data-mode=auto] {
    --pl-canvas: #15181C; --pl-surface: #1D2126; --pl-sunk: #181B1F; --pl-ink: #E7EAEE; --pl-muted: #A3ABB5; --pl-faint: #7D8590;
    --pl-line: #2D3339; --pl-accent: #7FA7D1; --pl-accent-ink: #0F1A26; --pl-accent-soft: #22303F;
    --pl-bad: #F97066; --pl-bad-soft: #3A1E1C; --pl-ok: #6FCF97;
  }
}
.pl-root[data-density=compact] { --pl-row: 36px; --pl-space: 6px; --pl-size: 13px; }
@keyframes pl-in { from { opacity: 0; transform: translateY(8px); } to { opacity: 1; transform: none; } }
`;

const rules = `
.pl-root, .pl-root * { box-sizing: border-box; margin: 0; padding: 0; border: 0 solid var(--pl-line); background: none;
  font-family: var(--pl-font); font-size: var(--pl-size); line-height: 1.45; color: inherit; text-decoration: none;
  letter-spacing: normal; text-transform: none; text-align: left; box-shadow: none; min-width: 0; float: none; }
.pl-root { color: var(--pl-ink); background: var(--pl-surface); height: 100%; display: flex; flex-direction: column; overflow: hidden;
  border: 1px solid var(--pl-line); border-radius: var(--pl-radius); position: relative; }
.pl-root :focus-visible { outline: 2px solid var(--pl-accent); outline-offset: 2px; }
.pl-root button { cursor: pointer; border-radius: calc(var(--pl-radius) - 2px); display: inline-flex; align-items: center; gap: 4px; }
.pl-root button:disabled { cursor: default; opacity: 0.55; }
.pl-root ul, .pl-root ol { list-style: none; }
.pl-root img { max-width: 100%; display: block; }
.pl-root a { color: var(--pl-accent); text-decoration: underline; }
.pl-sr { position: absolute; width: 1px; height: 1px; overflow: hidden; clip: rect(0 0 0 0); white-space: nowrap; }
.pl-note { padding: calc(var(--pl-space) * 2); color: var(--pl-muted); }
.pl-alert { padding: var(--pl-space) calc(var(--pl-space) * 2); color: var(--pl-bad); background: var(--pl-bad-soft); font-size: 13px; }
.pl-state { padding: 4px calc(var(--pl-space) * 2); font-size: 12px; color: var(--pl-muted); background: var(--pl-sunk); border-bottom-width: 1px; }

.pl-btn { background: var(--pl-accent); color: var(--pl-accent-ink); padding: 8px 14px; font-weight: 600; }
.pl-ghost { color: var(--pl-muted); padding: 4px 8px; }
.pl-ghost:hover { background: var(--pl-sunk); color: var(--pl-ink); }

.pl-av { width: 32px; height: 32px; flex: none; display: grid; place-items: center; font-size: 12px; font-weight: 600;
  border-radius: 50%; background: var(--pl-accent-soft); color: var(--pl-accent); overflow: hidden; }
.pl-av img { width: 100%; height: 100%; object-fit: cover; }
.pl-badge { min-width: 20px; height: 20px; padding: 0 6px; border-radius: 10px; background: var(--pl-accent); color: var(--pl-accent-ink);
  font-size: 11px; font-weight: 600; display: inline-grid; place-items: center; }

.pl-inbox { display: grid; grid-template-columns: minmax(220px, 300px) 1fr; height: 100%; min-height: 0; flex: 1; }
.pl-list { border-right-width: 1px; overflow-y: auto; min-height: 0; }
.pl-item { width: 100%; display: flex; gap: 10px; padding: 10px 16px; align-items: flex-start; border-bottom-width: 1px; border-radius: 0; }
.pl-item:hover, .pl-item[aria-current=true] { background: var(--pl-sunk); }
.pl-item-t { flex: 1; min-width: 0; display: flex; flex-direction: column; }
.pl-item-n { display: flex; justify-content: space-between; gap: 8px; font-weight: 600; }
.pl-item-p { color: var(--pl-muted); white-space: nowrap; overflow: hidden; text-overflow: ellipsis; font-size: 13px; }
.pl-time { font-size: 12px; color: var(--pl-faint); font-weight: 400; }
.pl-root .pl-back { display: none; }
@container parley (max-width: 640px) {
  .pl-inbox { grid-template-columns: 1fr; }
  .pl-inbox[data-open=true] .pl-list { display: none; }
  .pl-inbox[data-open=false] .pl-pane { display: none; }
  .pl-root .pl-back { display: inline-flex; }
  .pl-chat[data-thread=true] .pl-main { display: none; }
}
.pl-container { container: parley / inline-size; height: 100%; display: flex; flex-direction: column; min-height: 0; }

.pl-pane { display: flex; flex-direction: column; min-height: 0; height: 100%; }
.pl-chat { display: grid; grid-template-columns: 1fr; height: 100%; min-height: 0; flex: 1; }
.pl-chat[data-thread=true] { grid-template-columns: 1fr minmax(260px, 40%); }
.pl-main, .pl-thread { display: flex; flex-direction: column; min-height: 0; height: 100%; }
.pl-thread { border-left-width: 1px; }
.pl-head { display: flex; align-items: center; gap: var(--pl-space); padding: 8px 16px; min-height: calc(var(--pl-row) + 4px); border-bottom-width: 1px; }
.pl-head h2 { font-size: 15px; font-weight: 600; flex: 1; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.pl-sub { font-size: 12px; color: var(--pl-muted); }
.pl-log { flex: 1; overflow-y: auto; padding: 16px; min-height: 0; }
.pl-msgs { display: flex; flex-direction: column; gap: 14px; }
.pl-older { align-self: center; font-size: 13px; color: var(--pl-accent); padding: 4px 8px; }

.pl-m { display: flex; gap: 10px; content-visibility: auto; contain-intrinsic-size: auto 56px; }
.pl-m-body { flex: 1; min-width: 0; }
.pl-m-who { display: flex; gap: 8px; align-items: baseline; font-weight: 600; font-size: 13px; }
.pl-m-text { white-space: pre-wrap; overflow-wrap: anywhere; margin-top: 2px; }
.pl-m-meta { font-size: 12px; color: var(--pl-faint); font-weight: 400; }
.pl-m-fail { color: var(--pl-bad); }
.pl-m-deleted { color: var(--pl-faint); font-style: italic; }
.pl-m-tools { display: flex; gap: 2px; flex-wrap: wrap; margin-top: 4px; }
@media (hover: hover) {
  .pl-m { position: relative; }
  .pl-m .pl-m-tools { position: absolute; top: 0; right: 0; margin-top: 0; padding: 2px; background: var(--pl-surface); border-width: 1px;
    border-radius: var(--pl-radius); opacity: 0; }
  .pl-m:hover .pl-m-tools, .pl-m:focus-within .pl-m-tools { opacity: 1; }
}
.pl-m-tools button { font-size: 12px; color: var(--pl-muted); padding: 2px 6px; }
.pl-m-tools button:hover { background: var(--pl-sunk); color: var(--pl-ink); }
.pl-reacts { display: flex; gap: 6px; flex-wrap: wrap; margin-top: 6px; }
.pl-react { border-width: 1px; border-radius: 12px; padding: 0 8px; font-size: 12px; color: var(--pl-muted); }
.pl-react[aria-pressed=true] { border-color: var(--pl-accent); background: var(--pl-accent-soft); color: var(--pl-ink); }
.pl-picker { display: flex; gap: 2px; padding: 4px; border-width: 1px; border-radius: var(--pl-radius); background: var(--pl-surface); width: max-content; margin-top: 4px; }
.pl-picker button { font-size: 16px; padding: 2px 6px; }
.pl-file { display: inline-flex; gap: 8px; align-items: center; margin-top: 6px; padding: 6px 10px; border-width: 1px; border-radius: var(--pl-radius);
  font-size: 13px; color: var(--pl-ink); }
.pl-thumb { margin-top: 6px; max-width: 240px; border-radius: var(--pl-radius); border-width: 1px; overflow: hidden; }
.pl-preview { margin-top: 6px; border-left-width: 3px; border-left-color: var(--pl-accent); padding: 6px 10px; max-width: 420px; background: var(--pl-sunk);
  border-radius: 0 var(--pl-radius) var(--pl-radius) 0; display: flex; flex-direction: column; gap: 2px; }
.pl-preview-site { font-size: 12px; color: var(--pl-muted); }
.pl-preview-title { font-weight: 600; }
.pl-preview-desc { font-size: 13px; color: var(--pl-muted); }
.pl-preview img { margin-top: 4px; max-height: 160px; border-radius: 4px; }
.pl-replies { margin-top: 4px; font-size: 12px; color: var(--pl-accent); padding: 2px 0; }
.pl-typing { min-height: 20px; padding: 0 16px; font-size: 12px; color: var(--pl-muted); }

.pl-composer { border-top-width: 1px; padding: 12px 16px; display: flex; flex-direction: column; gap: 6px; }
.pl-composer-row { display: flex; gap: 8px; align-items: flex-end; }
.pl-input { flex: 1; border-width: 1px; border-radius: var(--pl-radius); padding: 8px 12px; resize: none; max-height: 160px; background: var(--pl-surface);
  color: var(--pl-ink); }
.pl-input::placeholder { color: var(--pl-faint); }
.pl-chips { display: flex; gap: 6px; flex-wrap: wrap; }
.pl-chip { display: inline-flex; gap: 6px; align-items: center; border-width: 1px; border-radius: 12px; padding: 2px 4px 2px 10px; font-size: 12px; }
.pl-chip button { padding: 0 6px; color: var(--pl-muted); }
.pl-edit { display: flex; flex-direction: column; gap: 6px; margin-top: 4px; }
.pl-edit-row { display: flex; gap: 6px; }

.pl-launcher-btn { position: fixed; right: 20px; bottom: 20px; width: 56px; height: 56px; border-radius: 50%; background: var(--pl-accent);
  color: var(--pl-accent-ink); justify-content: center; box-shadow: 0 4px 14px rgb(0 0 0 / 0.18); z-index: 2147483000; }
.pl-launcher-btn .pl-badge { position: absolute; top: -2px; right: -2px; background: var(--pl-bad); color: #fff; }
.pl-launcher-panel { position: fixed; right: 20px; bottom: 88px; width: min(760px, calc(100vw - 40px)); height: min(600px, calc(100vh - 120px));
  z-index: 2147483000; box-shadow: 0 8px 30px rgb(0 0 0 / 0.2); border-radius: var(--pl-radius); }
.pl-launcher { border: 0; background: none; overflow: visible; }

@media (prefers-reduced-motion: no-preference) {
  .pl-launcher-panel { animation: pl-in 120ms ease-out; }
}
`;

/** Adds !important to every declaration that is not a custom property. */
export function important(css: string): string {
  return css.replace(/(^|[{;\s])((?!--)[a-z-]+)\s*:\s*([^;{}]+?)\s*;/g, (_m, pre: string, prop: string, value: string) =>
    value.endsWith("!important") ? `${pre}${prop}: ${value};` : `${pre}${prop}: ${value} !important;`,
  );
}

export const css = `@layer parley {${tokens}${important(rules)}}`;

/** Adds the widget's style element to the document once. */
export function injectStyles(): void {
  if (typeof document === "undefined" || document.getElementById("parley-styles")) return;
  const el = document.createElement("style");
  el.id = "parley-styles";
  el.textContent = css;
  document.head.prepend(el);
}
