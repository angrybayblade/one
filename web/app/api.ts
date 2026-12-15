export async function api<T>(
  path: string,
  method = "GET",
  body?: unknown,
  headers?: Record<string, string>,
): Promise<T> {
  const r = await fetch("/api/v1" + path, {
    method,
    credentials: "same-origin",
    redirect: "error",
    headers: { "Content-Type": "application/json", ...headers },
    body: body === undefined ? undefined : JSON.stringify(body),
  });
  const data = await r.json();
  if (!r.ok) {
    if (r.status === 401 && path !== "/login" && path !== "/setup" && !path.startsWith("/mfa/"))
      window.dispatchEvent(new Event("one-session-expired"));
    throw new Error(data.error || "Request failed");
  }
  return data;
}
