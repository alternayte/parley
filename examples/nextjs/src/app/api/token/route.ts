// The token route. A real app signs a user token after its own sign-in and takes the user ID from its session.
// This example takes the user ID from the sign-in form. It upserts the user with a server token, then returns a user
// token. The app secret never leaves the server.
import { createParleyClient, createUserToken, upsertUsers, type Problem } from "@parley/server";

const userIdPattern = /^[A-Za-z0-9_.@-]{1,64}$/;

export async function POST(req: Request): Promise<Response> {
  const baseUrl = process.env.PARLEY_URL ?? "http://localhost:8080";
  const apiKey = process.env.PARLEY_API_KEY ?? "";
  const secret = process.env.PARLEY_APP_SECRET ?? "";
  if (!apiKey || !secret) return Response.json({ error: "Set PARLEY_API_KEY and PARLEY_APP_SECRET." }, { status: 500 });

  const { user_id, name } = (await req.json()) as { user_id?: string; name?: string };
  if (!user_id || !userIdPattern.test(user_id)) {
    return Response.json({ error: "user_id: 1 to 64 of A-Z a-z 0-9 _ . @ -" }, { status: 400 });
  }

  const client = createParleyClient({ baseUrl, apiKey, secret });
  try {
    const { error } = await upsertUsers({ client, body: { users: [{ id: user_id, name: name || user_id }] } });
    // error is a Problem from Parley, or the network error when the request does not reach Parley.
    if (error) {
      const problem = error as Partial<Problem>;
      return Response.json({ error: `upsert user: ${problem.detail ?? problem.title ?? String(error)}` }, { status: 502 });
    }
  } catch (err) {
    return Response.json({ error: `upsert user: ${String(err)}` }, { status: 502 });
  }

  return Response.json({ token: createUserToken(secret, user_id) });
}
