// The Parley docs site (Starlight). `bun run build` writes dist/; a broken internal link fails the build.
import starlight from "@astrojs/starlight";
import { defineConfig } from "astro/config";
import starlightLinksValidator from "starlight-links-validator";

export default defineConfig({
  site: "https://parley-docs.pages.dev",
  integrations: [
    starlight({
      title: "Parley",
      description: "In-app messaging that you host yourself.",
      social: [{ icon: "github", label: "GitHub", href: "https://github.com/alternayte/parley" }],
      editLink: { baseUrl: "https://github.com/alternayte/parley/edit/main/site/" },
      plugins: [starlightLinksValidator({ errorOnRelativeLinks: false })],
      sidebar: [
        { label: "Start", items: ["index", { autogenerate: { directory: "quickstart" } }] },
        { label: "Guides", items: [{ autogenerate: { directory: "guides" } }] },
        { label: "Examples", items: [{ autogenerate: { directory: "examples" } }] },
        { label: "Reference", items: [{ autogenerate: { directory: "reference" } }] },
      ],
    }),
  ],
});
