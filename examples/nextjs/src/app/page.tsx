// The page renders on the server for each request, so it reads PARLEY_URL and PARLEY_API_KEY at run time. The API key
// is public. The app secret stays on the server: only the token route reads it.
import { Chat } from "./chat";

export const dynamic = "force-dynamic";

export default function Page() {
  const baseUrl = process.env.PARLEY_URL ?? "http://localhost:8080";
  const apiKey = process.env.PARLEY_API_KEY ?? "";
  if (!apiKey || !process.env.PARLEY_APP_SECRET) {
    return (
      <main className="card">
        <h1>Parley example (Next.js)</h1>
        <p className="error">Set PARLEY_API_KEY and PARLEY_APP_SECRET. The dashboard shows both when you create an app.</p>
      </main>
    );
  }
  return <Chat baseUrl={baseUrl} apiKey={apiKey} />;
}
