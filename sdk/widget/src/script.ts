// The script-tag build: <script src="parley-widget.js"></script> defines window.Parley and the custom elements.
import { Parley } from "./index.ts";

declare global {
  interface Window {
    Parley: typeof Parley;
  }
}

window.Parley = Parley;
