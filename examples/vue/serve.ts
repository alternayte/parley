// The Vue 3 example: a Vue app that signs in and mounts the widget's custom elements. See ../shared/server.ts.
import { serveExample } from "../shared/server.ts";

await serveExample({
  dir: import.meta.dir,
  entry: "src/main.ts",
  define: { __VUE_OPTIONS_API__: "false", __VUE_PROD_DEVTOOLS__: "false", __VUE_PROD_HYDRATION_MISMATCH_DETAILS__: "false" },
});
