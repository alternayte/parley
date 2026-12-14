// @parley/widget: the chat widget as custom elements. Call Parley.init once; then place the elements in the page.
import { defineElements } from "./elements.ts";
import { supportedLocales } from "./i18n.ts";
import { current, init, setLocale, setTheme } from "./runtime.ts";

export type { InitOptions, Theme } from "./runtime.ts";
export { ParleyChannel, ParleyInbox, ParleyLauncher } from "./elements.ts";
export { css } from "./styles.ts";

defineElements();

export const Parley = {
  init,
  setLocale,
  setTheme,
  locales: supportedLocales,
  /** The client that Parley.init made, for the host's own calls. */
  get client() {
    return current().client;
  },
};

export default Parley;
