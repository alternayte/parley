import { test } from "@playwright/test";
import { examples, startExample } from "../lib/stack";
import { chatThroughWidget } from "../lib/widget";

for (const name of ["vue", "react"] as const) {
  test.describe(`${name} example`, () => {
    let stop: () => void;
    test.beforeAll(async () => {
      stop = await startExample(name);
    });
    test.afterAll(() => stop?.());

    test(`SCN-UX-002 the ${name} example mounts the widget; users send, receive, react, thread and upload`, async ({ browser }) => {
      await chatThroughWidget(browser, examples[name].origin);
    });
  });
}
