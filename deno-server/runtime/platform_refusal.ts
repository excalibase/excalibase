// A platform call a customer's function made was refused. For a refusal the
// caller can act on, the platform's own sentence is the reason; anything else
// (a platform failure) is named by status only.

const EXPLAINED = new Set([400, 409, 413, 429]);
const MAX_REASON = 200;

export async function platformRefusal(label: string, res: Response): Promise<Error> {
  const text = await res.text();
  console.warn(`[runtime] ${label}: provisioning returned ${res.status}: ${text.slice(0, MAX_REASON)}`);
  const message = `${label}: the platform rejected the request (status ${res.status})`;
  const reason = EXPLAINED.has(res.status) ? reasonOf(text) : "";
  return new Error(reason === "" ? message : `${message}: ${reason}`);
}

function reasonOf(body: string): string {
  try {
    const parsed = JSON.parse(body) as { error?: unknown };
    return typeof parsed?.error === "string" ? parsed.error.slice(0, MAX_REASON) : "";
  } catch {
    return "";
  }
}
