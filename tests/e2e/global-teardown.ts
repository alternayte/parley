// SCN-CORE-010: the logs of every service of the stack hold no secret that the run used.
import { compose, state } from "./lib/stack";

export default async function globalTeardown(): Promise<void> {
  const s = state();
  for (const pid of s.examplePids ?? []) {
    try {
      process.kill(-pid); // the process group: bun and anything it started
    } catch {
      // already gone
    }
  }
  const master = compose(["exec", "-T", "parley", "cat", "/secrets/master_key"]).trim();
  const secrets: Record<string, string> = {
    "acme app secret": s.acme.secret,
    "other app secret": s.other.secret,
    "operator password": s.operator.password,
    "master key": master,
    "bootstrap admin password": "bootstrap admin password 1",
    "new operator password": "a new operator password",
  };
  const logs = compose(["logs", "--no-color"]);
  const found = Object.entries(secrets)
    .filter(([, v]) => v && logs.includes(v))
    .map(([k]) => k);
  if (found.length > 0) throw new Error(`SCN-CORE-010: the stack logs hold these secrets: ${found.join(", ")}`);
}
