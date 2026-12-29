// The API calls. Every URL is relative to the page, so the UI works behind a
// reverse proxy that serves it under a path prefix.

const TOKEN_KEY = "netwatch_token";
export const token = {
  get: () => localStorage.getItem(TOKEN_KEY) || "",
  set: (value) => localStorage.setItem(TOKEN_KEY, value),
  clear: () => localStorage.removeItem(TOKEN_KEY),
};

// session.expired runs when the daemon refuses the stored token.
export const session = { expired: () => {} };

export class ApiError extends Error {
  constructor(status, message) {
    super(message);
    this.status = status;
  }
}

// request sends one call and returns the response. The route is a literal such
// as "POST monitors/{id}/check": a Go test reads these and checks each one.
export async function request(route, { id, query, body, bearer, signal } = {}) {
  const [method, path] = route.split(" ");
  const url = "api/v1/" + path.replace("{id}", encodeURIComponent(id)) + (query ? "?" + new URLSearchParams(query) : "");
  const secret = bearer ?? token.get();
  const headers = {};
  if (secret) headers.Authorization = "Bearer " + secret;
  if (body) headers["Content-Type"] = "application/json";
  let res;
  const silence = "No answer from netwatch.";
  try {
    res = await fetch(url, { method, headers, signal, cache: "no-store", body: body && JSON.stringify(body) });
  } catch (err) {
    if (signal?.aborted) throw err;
    throw new ApiError(0, silence);
  }
  if (res.ok) return res;
  if (res.status === 401 && bearer === undefined) session.expired();
  const answer = await res.json().catch(() => ({}));
  // A proxy answers 502 to 504 for a daemon that is gone.
  throw new ApiError(res.status, answer.error || (res.status >= 502 && res.status <= 504 ? silence : "netwatch answered " + res.status + "."));
}

export async function call(route, options) {
  return (await request(route, options)).json();
}

// readEvents calls onEvent(name, data) for each server-sent event. It returns
// when the stream ends.
export async function readEvents(body, onEvent) {
  const reader = body.pipeThrough(new TextDecoderStream()).getReader();
  let text = "";
  for (;;) {
    const { value, done } = await reader.read();
    if (done) return;
    text += value;
    let end;
    while ((end = text.indexOf("\n\n")) >= 0) {
      const field = (name) => text.slice(0, end).split("\n").filter((l) => l.startsWith(name + ": ")).map((l) => l.slice(name.length + 2)).join("\n");
      const name = field("event");
      const data = field("data");
      text = text.slice(end + 2);
      if (data) onEvent(name, JSON.parse(data));
    }
  }
}
