// The live stream. It reads the stream with fetch, because an EventSource
// cannot send the token in a header and would need it in the URL.

import { readEvents, request } from "./api.js";

const SILENCE = 15_000; // the daemon sends every 2 s, so this is a dead connection
const FIRST_DELAY = 1000;
const MAX_DELAY = 30_000;

// follow keeps the stream open until stop() is called. It calls
// onData({at, rows, stale}) for each update, onProblem(text) when the daemon
// reports that it has no new data, and onLost(time of the next try, text). The
// text is empty unless the daemon answered and said why it cannot serve.
export function follow({ onData, onProblem, onLost }) {
  let stopped = false;
  let connection;
  let wake = () => {};

  async function run() {
    let delay = FIRST_DELAY;
    while (!stopped) {
      connection = new AbortController();
      const { signal } = connection;
      let watchdog;
      let why = "";
      const alive = () => {
        clearTimeout(watchdog);
        watchdog = setTimeout(() => connection.abort(), SILENCE);
      };
      try {
        alive();
        const res = await request("GET events", { signal });
        await readEvents(res.body, (name, data) => {
          alive();
          if (data.rows !== undefined) {
            delay = FIRST_DELAY;
            onData(data);
          } else if (name === "error") onProblem(data.error);
        });
      } catch (err) {
        if (err.status === 401) return; // the sign-in form starts a new stream
        if (err.status === 500) why = err.message; // a proxy answers 502 to 504 for a daemon that is gone
      } finally {
        clearTimeout(watchdog);
      }
      if (stopped) return;
      onLost(Date.now() + delay, why);
      await new Promise((resolve) => {
        wake = resolve;
        setTimeout(resolve, delay);
      });
      delay = Math.min(delay * 2, MAX_DELAY);
    }
  }
  run();

  return {
    retry: () => wake(),
    stop() {
      stopped = true;
      connection.abort();
      wake();
    },
  };
}
