---
title: Next.js
description: Mint user tokens in a Next.js route handler and mount the Parley widget in a client component.
sidebar:
  order: 4
---

The Next.js example is an App Router app. The app secret stays on the server. It shows:

- A route handler, `POST /api/token`, that upserts the user and signs a user token with `@parley/server`.
- A server component that reads the Parley URL and the API key at run time and passes them to the client component.
- A client component that loads `@parley/widget` in the browser only and mounts the chat.
- `ParleyProvider`, `useParley` and `useInbox` from `@parley/react`.

The source is in `examples/nextjs`.

## Before you start

1. Start Parley. See [Docker Compose](/quickstart/compose/).
2. Install [Bun](https://bun.sh).
3. In the dashboard, create an app. Copy the API key and the app secret.
4. On the app page, add `http://localhost:5173` to the allowed browser origins. Save.

## Run the example

From the repository root:

```sh
bun install
cd examples/nextjs
PARLEY_API_KEY=<api key> PARLEY_APP_SECRET=<app secret> bun run dev
```

The `dev` script builds the SDK packages, then starts `next dev` on port 5173.

For a production build:

```sh
bun run build
PARLEY_API_KEY=<api key> PARLEY_APP_SECRET=<app secret> bun run start
```

The `build` script builds the SDK packages, then runs `next build`. The `start` script runs `next start` on port 5173.
`bun run typecheck` checks the types of the example.

1. Open `http://localhost:5173` in two browsers.
2. Sign in as `ana` in one browser and as `ben` in the other.
3. As `ana`, open a 1:1 with `ben`. Send a message.

## Environment variables

| Variable            | Default                 | What it does                                                 |
| ------------------- | ----------------------- | ------------------------------------------------------------ |
| `PARLEY_URL`        | `http://localhost:8080` | The Parley base URL. The server and the browser both use it. |
| `PARLEY_API_KEY`    | none, required          | The public API key of the app.                               |
| `PARLEY_APP_SECRET` | none, required          | The app secret. Only the route handler reads it.             |

Do not give the app secret a `NEXT_PUBLIC_` name. Next.js copies `NEXT_PUBLIC_` variables into the browser bundle.

## Key code

`src/app/api/token/route.ts` makes a server client, upserts the user and returns a user token. A real app takes the
user ID from its own sign-in session. The example takes it from the sign-in form:

```ts
import { createParleyClient, createUserToken, upsertUsers, type Problem } from "@parley/server";

export async function POST(req: Request): Promise<Response> {
  // ...
  const client = createParleyClient({ baseUrl, apiKey, secret });
  const { error } = await upsertUsers({ client, body: { users: [{ id: user_id, name: name || user_id }] } });
  // ...
  return Response.json({ token: createUserToken(secret, user_id) });
}
```

`createParleyClient` adds the API key and a new server token to each request. `createUserToken` signs a user token
that expires in one hour.

`src/app/page.tsx` renders on each request, so it reads the environment at run time:

```tsx
export const dynamic = "force-dynamic";

export default function Page() {
  const baseUrl = process.env.PARLEY_URL ?? "http://localhost:8080";
  const apiKey = process.env.PARLEY_API_KEY ?? "";
  // ...
  return <Chat baseUrl={baseUrl} apiKey={apiKey} />;
}
```

`src/app/chat.tsx` is a client component. The widget defines custom elements when it loads, so the component imports
it after sign-in, in the browser:

```tsx
let token: string | undefined = await getToken(user_id, name);
const { Parley } = await import("@parley/widget");
onClient(
  await Parley.init({
    baseUrl,
    apiKey,
    tokenProvider: async () => {
      if (token) {
        const t = token;
        token = undefined;
        return t;
      }
      return getToken(user_id, name);
    },
  }),
);
```

The component then gives the client to `ParleyProvider`, like the [React example](/examples/react/).

The `@parley/*` packages are workspace packages outside the example folder. `next.config.ts` sets the Turbopack root
to the repository root:

```ts
const config: NextConfig = {
  turbopack: { root: join(import.meta.dirname, "../..") },
};
```

## Related pages

- [React example](/examples/react/)
- [ASP.NET Core example](/examples/aspnet/)
- [API reference](/reference/api/)
